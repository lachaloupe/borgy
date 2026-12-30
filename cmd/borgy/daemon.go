package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/leader"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/cli"
)

// home returns the cluster's directory, which it makes if there is none.
func home(ctx context.Context) (string, error) {
	dir, err := filepath.Abs(BorgyArgsFrom(ctx).Home)
	if err != nil {
		return "", err
	}
	return dir, os.MkdirAll(dir, 0o700)
}

// Files of the directory, besides the leader's.
const (
	socketFile = "borgy.sock"
	lockFile   = "daemon.lock"
	logFile    = "daemon.log"
)

// RunDaemonRun runs borgy in the foreground, until it is interrupted: the jobs go on without it.
func RunDaemonRun(ctx context.Context) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	// Nobody else reads what it writes, but the commands' files are as usual.
	umask := syscall.Umask(0o077)
	slog.SetDefault(slog.New(slog.NewTextHandler(cli.Stderr(ctx), nil)))
	lock, err := runner.Lock(filepath.Join(dir, lockFile))
	if errors.Is(err, runner.ErrLocked) {
		return errors.New("borgy already runs here")
	} else if err != nil {
		return err
	}
	defer lock.Close()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Another version may take the file's place, and not that of what leads to it.
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	dirs := runner.Dirs(filepath.Join(dir, leader.JobsDir))
	local := &runner.Local{Command: runner.Command{Dirs: dirs, Exe: exe, Umask: umask}, Docker: runner.Docker{Dirs: dirs}}
	return leader.Run(ctx, dir, filepath.Join(dir, socketFile), local)
}

// RunDaemonStop stops borgy: the jobs go on without it, and the next command starts it again.
func RunDaemonStop(ctx context.Context) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	lock := filepath.Join(dir, lockFile)
	pid, err := runner.LockOwner(lock)
	if err != nil {
		return err
	}
	if pid == 0 {
		return errors.New("borgy doesn't run here")
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return poll(ctx, 30*time.Second, "it still runs", func() (bool, error) {
		now, err := runner.LockOwner(lock)
		return now != pid, err
	})
}

// poll waits for done, or says problem.
func poll(ctx context.Context, limit time.Duration, problem string, done func() (bool, error)) error {
	ctx, cancel := context.WithTimeoutCause(ctx, limit, errors.New(problem))
	defer cancel()
	for {
		if ok, err := done(); ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// leaderError says why there is no leader to ask.
type leaderError struct{ error }

// connect returns a client of the leader, which its requests start if there is none.
func connect(ctx context.Context) (*api.Client, error) {
	dir, err := home(ctx)
	if err != nil {
		return nil, err
	}
	return api.NewClient(func(ctx context.Context) (net.Conn, error) {
		c, err := dialOrStart(ctx, dir)
		if err != nil {
			return nil, leaderError{err}
		}
		return c, nil
	}), nil
}

func dialOrStart(ctx context.Context, dir string) (net.Conn, error) {
	c, err := dial(dir)
	if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) {
		return c, err
	}
	ended, err := startLeader(dir)
	if err != nil {
		return nil, err
	}
	failures := 0
	err = poll(ctx, 30*time.Second, "the leader doesn't start", func() (bool, error) {
		var err error
		if c, err = dial(dir); err == nil {
			return true, nil
		}
		select {
		case <-ended:
		default:
			return false, nil
		}
		// It ends at once if another leader has the lock, which may be ending itself: then this one is to start again.
		if pid, err := runner.LockOwner(filepath.Join(dir, lockFile)); err != nil || pid != 0 {
			return false, err
		}
		if failures++; failures > 3 {
			return false, errors.New("the leader doesn't start")
		}
		ended, err = startLeader(dir)
		return false, err
	})
	if err != nil && ctx.Err() == nil {
		err = fmt.Errorf("%w: see %s%s", err, filepath.Join(dir, logFile), lastLine(dir))
	}
	return c, err
}

func dial(dir string) (net.Conn, error) { return net.Dial("unix", filepath.Join(dir, socketFile)) }

// startLeader starts a leader in the background, in a session of its own, for it to outlive this command and its terminal.
// ended is closed if it ends meanwhile.
func startLeader(dir string) (ended <-chan struct{}, err error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	log, err := os.OpenFile(filepath.Join(dir, logFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	cmd := exec.Command(exe, "--home", dir, "daemon", "run")
	cmd.Dir, cmd.Stdout, cmd.Stderr = "/", log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		cmd.Wait()
		close(done)
	}()
	return done, nil
}

// lastLine returns the last line of the leader's log, if any.
func lastLine(dir string) string {
	data, _ := os.ReadFile(filepath.Join(dir, logFile))
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return ""
	}
	return ", which ends with: " + string(data[bytes.LastIndexByte(data, '\n')+1:])
}
