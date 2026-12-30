package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lachaloupe/borgy/internal/job"
)

// Docker runs images, with the docker command, which knows how to reach Docker and the registries' credentials.
type Docker struct {
	Dirs Dirs
	// Cluster is the cluster's ID, for the containers' labels.
	Cluster string
}

func (d *Docker) name(j job.Job) string { return "borgy-" + j.ID }

// docker runs the docker command, and returns its output, or why it failed.
func docker(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if _, ok := errors.AsType[*exec.ExitError](err); ok {
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return "", errors.New(message)
		}
	}
	return stdout.String(), err
}

// Check says why Docker doesn't answer, if so.
func (d *Docker) Check(ctx context.Context) error {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := docker(c, "version", "--format", "{{.Server.Version}}"); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("docker is %w: %w", ErrUnavailable, err)
	}
	return nil
}

// Start makes the job's container, whose name is the job's so that there can't be two, and starts it.
func (d *Docker) Start(ctx context.Context, j job.Job) error {
	state, err := d.inspect(ctx, j)
	if err != nil {
		return err
	}
	if state == nil {
		if err := d.create(ctx, j); err != nil {
			return d.reason(ctx, err)
		}
		if state, err = d.inspect(ctx, j); err != nil {
			return err
		}
	}
	if state == nil || state.Status != "created" || state.ExitCode != 0 {
		return nil
	}
	if _, err := docker(ctx, "container", "start", d.name(j)); err != nil {
		// Docker says why in the container's state too, if the command is what is wrong.
		if state, inspectErr := d.inspect(ctx, j); inspectErr == nil && state != nil && state.status().Phase == Ended {
			return nil
		}
		return d.reason(ctx, err)
	}
	return nil
}

// containerEnv is what a container gets, but for what its image says.
func containerEnv(j job.Job) []string {
	env := []string{"BORGY_JOB_ID=" + j.ID}
	if len(j.Given.GPUs) == 0 && mayHaveGPUs() {
		// Images ask for all of them, and get them if NVIDIA's runtime is Docker's default.
		env = append(env, "NVIDIA_VISIBLE_DEVICES=void")
	}
	return append(env, j.Spec.Env...)
}

func (d *Docker) create(ctx context.Context, j job.Job) error {
	if err := errors.Join(d.Dirs.make(j), d.Dirs.makeVolumes(j)); err != nil {
		return err
	}
	// In a file, as other users can see a command's arguments.
	env := d.Dirs.path(j, "env")
	if err := os.WriteFile(env, []byte(strings.Join(containerEnv(j), "\n")+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(env)
	args := []string{
		"container", "create", "--quiet", "--name", d.name(j), "--init",
		"--label", "borgy.cluster=" + d.Cluster, "--label", "borgy.job=" + j.ID,
		"--cpus", strconv.FormatFloat(float64(j.Spec.CPU)/1000, 'f', 3, 64),
		"--env-file", env,
		"--log-driver", "json-file",
	}
	if j.Service != "" {
		args = append(args, "--log-opt", "max-size=20m", "--log-opt", "max-file=3")
	} else {
		// All of the output, as output skips what it had already.
		args = append(args, "--log-opt", "max-size=1000t")
	}
	if j.Spec.Mem > 0 {
		args = append(args, "--memory", strconv.FormatInt(j.Spec.Mem, 10))
	}
	if len(j.Given.GPUs) > 0 {
		// The quotes are for docker, which reads it as CSV.
		args = append(args, "--gpus", `"device=`+strings.Join(j.Given.GPUs, ",")+`"`)
	}
	for _, v := range j.Spec.Volumes {
		args = append(args, "--mount", mount(v, j.Given.Volumes))
	}
	if j.Spec.Dir != "" {
		args = append(args, "--workdir", j.Spec.Dir)
	}
	_, err := docker(ctx, append(append(args, "--", j.Spec.Image), j.Spec.Command...)...)
	if err == nil || ctx.Err() != nil {
		return err
	}
	// A leader that ended meanwhile may have asked for it too.
	if state, inspectErr := d.inspect(ctx, j); inspectErr == nil && state != nil {
		return nil
	}
	return err
}

// reason tells an error of the job's from one of Docker that doesn't answer.
func (d *Docker) reason(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if check := d.Check(ctx); check != nil {
		return check
	}
	return err
}

type dockerState struct {
	Status     string
	ExitCode   int
	Error      string
	StartedAt  time.Time
	FinishedAt time.Time
}

func (s *dockerState) status() Status {
	r := Status{Phase: Running, Started: s.StartedAt}
	switch {
	case s.Status == "created" && s.ExitCode == 0:
		r.Phase = Missing
	// A container that couldn't start stays created, with the reason.
	case s.Status == "created", s.Status == "exited", s.Status == "dead":
		r.Phase, r.ExitCode, r.Error, r.Ended = Ended, s.ExitCode, s.Error, s.FinishedAt
	}
	return r
}

// inspect returns the state of the job's container, or nil if there is none.
func (d *Docker) inspect(ctx context.Context, j job.Job) (*dockerState, error) {
	out, err := docker(ctx, "container", "inspect", "--format", "{{json .State}}", d.name(j))
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such container") {
			return nil, nil
		}
		return nil, d.reason(ctx, err)
	}
	var s dockerState
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// Status asks Docker.
func (d *Docker) Status(ctx context.Context, j job.Job) (Status, error) {
	s, err := d.inspect(ctx, j)
	if err != nil || s == nil {
		return Status{}, err
	}
	return s.status(), nil
}

// Wait copies the container's output to the job's files until it ends.
func (d *Docker) Wait(ctx context.Context, j job.Job) error { return d.output(ctx, j, true) }

// Collect copies what is left of the container's output.
func (d *Docker) Collect(ctx context.Context, j job.Job) error {
	if s, err := d.inspect(ctx, j); err != nil || s == nil {
		return err
	}
	return d.output(ctx, j, false)
}

// output appends the container's output to the job's files: Docker gives all of it, so it skips as much as they have.
func (d *Docker) output(ctx context.Context, j job.Job, follow bool) error {
	if j.Service != "" {
		return d.serviceOutput(ctx, j, follow)
	}
	files, err := d.Dirs.Append(j)
	if err != nil {
		return err
	}
	defer files[0].Close()
	defer files[1].Close()
	out := [2]*skipper{{w: files[0], skip: files[0].Size}, {w: files[1], skip: files[1].Size}}
	path := fmt.Sprintf("/containers/%s/logs?stdout=1&stderr=1&follow=%t", d.name(j), follow)
	if err := dockerGet(ctx, path, func(r io.Reader) error {
		return frames(r, func(stream int, p []byte) error {
			_, err := out[stream].Write(p)
			return err
		})
	}); err != nil {
		return d.reason(ctx, err)
	}
	return nil
}

// dockerGet gets path of Docker's API, on a connection that the docker command opens, as it knows how.
// docker container logs would write its own errors where the job's go.
func dockerGet(ctx context.Context, path string, read func(io.Reader) error) error {
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, "docker", "system", "dial-stdio")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	defer cmd.Wait()
	defer cancel()
	req, err := http.NewRequest(http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return err
	}
	if err := req.Write(stdin); err != nil {
		return err
	}
	resp, err := http.ReadResponse(bufio.NewReader(stdout), req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var problem struct{ Message string }
		json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&problem)
		return fmt.Errorf("docker answers %s: %s", resp.Status, problem.Message)
	}
	return read(resp.Body)
}

// frames gives each piece of a container's output to piece, 0 for stdout and 1 for stderr: it comes after 8 bytes, the first of which says which it is, and the last four its length.
func frames(r io.Reader, piece func(stream int, p []byte) error) error {
	var buf []byte
	for {
		var header [8]byte
		if _, err := io.ReadFull(r, header[:]); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		// Docker cuts the lines that are longer than 16 KB.
		n := binary.BigEndian.Uint32(header[4:])
		if n > 16<<20 {
			return fmt.Errorf("docker gives %d bytes of output at once", n)
		}
		buf = slices.Grow(buf[:0], int(n))[:n]
		if _, err := io.ReadFull(r, buf); err != nil {
			return err
		}
		stream := 0
		if header[0] == 2 {
			stream = 1
		}
		if err := piece(stream, buf); err != nil {
			return err
		}
	}
}

// skipper leaves out the first bytes that it is given.
type skipper struct {
	w    io.Writer
	skip int64
}

func (s *skipper) Write(p []byte) (int, error) {
	n := min(int64(len(p)), s.skip)
	s.skip -= n
	if int(n) == len(p) {
		return len(p), nil
	}
	written, err := s.w.Write(p[n:])
	return int(n) + written, err
}

// Stop stops the container.
func (d *Docker) Stop(ctx context.Context, j job.Job) error {
	_, err := docker(ctx, "container", "stop", "-t", strconv.Itoa(int(Grace.Seconds())), d.name(j))
	return err
}

// Remove removes the container.
func (d *Docker) Remove(ctx context.Context, j job.Job) error {
	for again := false; ; again = true {
		if s, err := d.inspect(ctx, j); err != nil || s == nil {
			return err
		}
		_, err := docker(ctx, "container", "rm", "--force", "--volumes", d.name(j))
		if err == nil {
			return nil
		}
		// Docker may have been away just then.
		if err = d.reason(ctx, err); again || errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
			return err
		}
	}
}
