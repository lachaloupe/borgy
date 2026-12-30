// Package runner runs jobs on this machine, in a way that they outlive the leader.
//
// Something else than the leader is the authority on each job: a process of its own for a command (see Shim), and Docker for an image.
// The leader may thus end at any time: the next one asks for the job's status, and goes on from there.
package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/stream"
)

// Grace is how long a job has to end by itself once asked to stop.
const Grace = 10 * time.Second

// ErrUnavailable says that what runs jobs doesn't answer for now, which says nothing of the jobs.
var ErrUnavailable = errors.New("unavailable")

// Phase is where a job is at, for what runs it.
type Phase int

const (
	// Missing is for a job that was never started, or that nothing is left of.
	Missing Phase = iota
	Running
	Ended
	// Lost is for a job that was started, and whose end nobody saw.
	Lost
)

// Status is what became of a job.
type Status struct {
	Phase    Phase  `json:"phase"`
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
	// Started and Ended are when it did, if what runs it knows.
	Started time.Time `json:"started,omitzero"`
	Ended   time.Time `json:"ended,omitzero"`
}

// Runner runs jobs.
type Runner interface {
	// Start starts a job, unless it was started before, and returns once it runs, or ended.
	Start(ctx context.Context, j job.Job) error
	Status(ctx context.Context, j job.Job) (Status, error)
	// Wait returns once the job seems to have ended, or sooner: Status says.
	Wait(ctx context.Context, j job.Job) error
	// Stop asks the job to end, and has it end after Grace.
	Stop(ctx context.Context, j job.Job) error
	// Collect has all the output of a job that ended in its files.
	Collect(ctx context.Context, j job.Job) error
	// Remove removes what is left of a job that ended, but not its files.
	Remove(ctx context.Context, j job.Job) error
	// Exec runs a command in a job that runs, and returns a connection to it, in stream's Input and Output: it ends with ctx, or the job.
	Exec(ctx context.Context, j job.Job, e stream.Exec) (stream.Conn, error)
	// Dial connects to a port of a job that runs.
	Dial(ctx context.Context, j job.Job, port int) (stream.Conn, error)
}

// Local runs jobs on this machine: images in Docker, and commands as they are.
type Local struct {
	Command
	Docker
	// Version is this borgy's.
	Version string
}

func (l *Local) of(j job.Job) Runner {
	if j.Spec.Image != "" {
		return &l.Docker
	}
	return &l.Command
}

func (l *Local) Start(ctx context.Context, j job.Job) error { return l.of(j).Start(ctx, j) }
func (l *Local) Status(ctx context.Context, j job.Job) (Status, error) {
	return l.of(j).Status(ctx, j)
}
func (l *Local) Wait(ctx context.Context, j job.Job) error    { return l.of(j).Wait(ctx, j) }
func (l *Local) Stop(ctx context.Context, j job.Job) error    { return l.of(j).Stop(ctx, j) }
func (l *Local) Collect(ctx context.Context, j job.Job) error { return l.of(j).Collect(ctx, j) }
func (l *Local) Remove(ctx context.Context, j job.Job) error  { return l.of(j).Remove(ctx, j) }

// Protocol is this borgy's: it goes up when a leader asks more of its machines.
const Protocol = 1

// Info is what a machine has.
type Info struct {
	// CPU is in thousandths of a CPU, and Mem in bytes.
	CPU int64 `json:"cpu"`
	Mem int64 `json:"mem"`
	// Protocol is what the machine's borgy knows of the leader's requests: it refuses what it doesn't know in them.
	Protocol int `json:"protocol,omitempty"`
	// Version is that of its borgy: a release, or devel.
	Version string `json:"version,omitempty"`
	// GPUs are those that borgy can give to jobs.
	GPUs []GPU `json:"gpus,omitempty"`
	// Volumes is the directory of the volumes that nobody gave one to.
	Volumes string `json:"volumes,omitempty"`
	// Capabilities are what borgy finds by itself.
	Capabilities []string `json:"capabilities,omitempty"`
	// Lacks says why it doesn't have others, if there is more to say.
	Lacks map[string]string `json:"lacks,omitempty"`
}

// Info finds what the machine has.
func (l *Local) Info(ctx context.Context) (Info, error) {
	mem, err := memory()
	if err != nil {
		return Info{}, err
	}
	i := Info{CPU: int64(runtime.NumCPU()) * 1000, Mem: mem, Protocol: Protocol, Version: l.Version, Volumes: l.Command.Dirs.Volumes(), Capabilities: []string{runtime.GOOS, runtime.GOARCH}, Lacks: map[string]string{}}
	var gpuErr error
	var asked sync.WaitGroup
	asked.Go(func() { i.GPUs, gpuErr = gpus(ctx) })
	dockerErr := l.Docker.Check(ctx)
	asked.Wait()
	if dockerErr != nil {
		i.Lacks["docker"] = dockerErr.Error()
	} else {
		i.Capabilities = append(i.Capabilities, "docker")
	}
	if gpuErr != nil {
		i.Lacks["gpu"] = gpuErr.Error()
	} else if len(i.GPUs) > 0 {
		i.Capabilities = append(i.Capabilities, "gpu")
	}
	return i, ctx.Err()
}

// Files of a job's directory.
const (
	Stdout = "stdout"
	Stderr = "stderr"
)

// Dirs has a directory for each job, by ID.
type Dirs string

func (d Dirs) path(j job.Job, name ...string) string {
	return filepath.Join(append([]string{string(d), j.ID}, name...)...)
}

// File returns the path of one of a job's files.
func (d Dirs) File(j job.Job, name string) string { return d.path(j, name) }

// Clear removes all of a job's files.
func (d Dirs) Clear(j job.Job) error {
	if j.ID == "" || j.ID != filepath.Base(j.ID) {
		return fmt.Errorf("%q isn't a job's ID", j.ID)
	}
	return os.RemoveAll(d.path(j))
}

func (d Dirs) make(j job.Job) error { return os.MkdirAll(d.path(j), 0o700) }

// writeFile writes a file at once: whoever reads it finds all of it, or no file.
func writeFile(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
