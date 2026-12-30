package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/lachaloupe/borgy/internal/job"
)

// Command runs commands on the machine itself, each under a shim.
type Command struct {
	Dirs Dirs
	// Exe is borgy's executable.
	Exe string
	// Umask is for the commands.
	Umask int
}

// Start starts the job's shim.
func (c *Command) Start(_ context.Context, j job.Job) error {
	if err := errors.Join(c.Dirs.make(j), c.Dirs.makeVolumes(j)); err != nil {
		return err
	}
	for name, dir := range j.Given.Volumes {
		if _, err := os.Stat(dir); err != nil {
			return fmt.Errorf("the volume %s: %w", name, err)
		}
	}
	dir := j.Spec.Dir
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dir = home
	}
	data, err := json.Marshal(shimJob{Command: j.Spec.Command, Env: environment(os.Environ(), j), Dir: dir, Keep: keep(j)})
	if err != nil {
		return err
	}
	if err := writeFile(c.Dirs.path(j, shimSpec), data); err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	cmd := exec.Command(c.Exe, ShimCommand, c.Dirs.path(j), fmt.Sprintf("%o", c.Umask))
	cmd.ExtraFiles = []*os.File{w}
	// A session of its own: what ends the leader, or its terminal, doesn't end the shim.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return err
	}
	go cmd.Wait()
	problem, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if len(problem) > 0 {
		return errors.New(string(problem))
	}
	return nil
}

// environment is what a command gets of the leader's variables, which are those of whatever started it: only what most programs need, then the job's own.
func environment(leader []string, j job.Job) []string {
	var env []string
	for _, v := range leader {
		name, _, _ := strings.Cut(v, "=")
		switch name {
		case "HOME", "USER", "LOGNAME", "SHELL", "PATH", "LANG", "TZ", "TMPDIR":
			env = append(env, v)
		default:
			if strings.HasPrefix(name, "LC_") {
				env = append(env, v)
			}
		}
	}
	env = append(env, "BORGY_JOB_ID="+j.ID)
	if len(j.Given.GPUs) > 0 {
		env = append(env, "CUDA_VISIBLE_DEVICES="+strings.Join(j.Given.GPUs, ","))
	} else if mayHaveGPUs() {
		// Without it, CUDA has them all, and other jobs' too.
		env = append(env, "CUDA_VISIBLE_DEVICES=")
	}
	for name, dir := range j.Given.Volumes {
		env = append(env, job.Variable(name)+"="+dir)
	}
	return append(env, j.Spec.Env...)
}

// Status reads what the shim wrote, and whether it lives.
func (c *Command) Status(_ context.Context, j job.Job) (Status, error) {
	if s, err := c.result(j); err != nil || s.Phase == Ended {
		return s, err
	}
	pid, err := LockOwner(c.Dirs.path(j, shimLock))
	if err != nil {
		return Status{}, err
	}
	if pid != 0 {
		s := Status{Phase: Running}
		if info, err := os.Stat(c.Dirs.path(j, shimStarted)); err == nil {
			s.Started = info.ModTime()
		}
		return s, nil
	}
	// It may have ended since.
	if s, err := c.result(j); err != nil || s.Phase == Ended {
		return s, err
	}
	if _, err := os.Stat(c.Dirs.path(j, shimStarted)); errors.Is(err, fs.ErrNotExist) {
		return Status{Phase: Missing}, nil
	} else if err != nil {
		return Status{}, err
	}
	return Status{Phase: Lost}, nil
}

func (c *Command) result(j job.Job) (Status, error) {
	data, err := os.ReadFile(c.Dirs.path(j, shimExit))
	if errors.Is(err, fs.ErrNotExist) {
		return Status{}, nil
	} else if err != nil {
		return Status{}, err
	}
	var r shimResult
	if err := json.Unmarshal(data, &r); err != nil {
		return Status{}, err
	}
	return Status{Phase: Ended, ExitCode: r.Code, Error: r.Error, Started: r.Started, Ended: r.Ended}, nil
}

// Wait waits for the shim to end, which may not be a child of this process.
func (c *Command) Wait(ctx context.Context, j job.Job) error {
	for d := 10 * time.Millisecond; ; d = min(d*5/4, 500*time.Millisecond) {
		if pid, err := LockOwner(c.Dirs.path(j, shimLock)); err != nil || pid == 0 {
			return err
		}
		if err := sleep(ctx, d); err != nil {
			return err
		}
	}
}

// Stop asks the shim to stop the command.
func (c *Command) Stop(_ context.Context, j job.Job) error {
	pid, err := LockOwner(c.Dirs.path(j, shimLock))
	if err != nil || pid == 0 {
		return err
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// Collect has nothing to do: the command writes to the files itself.
func (c *Command) Collect(context.Context, job.Job) error { return nil }

// Remove has nothing to do: nothing is left of a command that ended.
func (c *Command) Remove(context.Context, job.Job) error { return nil }
