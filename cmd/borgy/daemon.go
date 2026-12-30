package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/leader"
	"github.com/lachaloupe/borgy/internal/release"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/service"
	"github.com/lachaloupe/borgy/internal/worker"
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

// Files of the directory, besides the leader's and the worker's.
const (
	socketFile = "borgy.sock"
	lockFile   = "daemon.lock"
	logFile    = "daemon.log"
)

// restartSignal has the daemon start again, as the file that borgy is by then.
const restartSignal = syscall.SIGUSR1

// RunDaemonRun runs borgy in the foreground, until it is interrupted: the jobs go on without it.
func RunDaemonRun(ctx context.Context) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	// Nobody else reads what it writes, but the commands' files are as usual.
	umask := syscall.Umask(0o077)
	slog.SetDefault(slog.New(slog.NewTextHandler(cli.Stderr(ctx), nil)))
	parent := ctx
	ctx, unnotify := signal.NotifyContext(parent, restartSignal)
	defer unnotify()
	exe, err := runDaemon(ctx, dir, umask)
	// Whatever the signal interrupted, such as its start.
	asked := ctx.Err() != nil && parent.Err() == nil && exe != ""
	if asked || errors.Is(err, worker.ErrRestart) {
		// The same process, for whatever started it to see no difference.
		syscall.Umask(umask)
		return syscall.Exec(exe, append([]string{exe}, os.Args[1:]...), os.Environ())
	}
	return err
}

// runDaemon leads the cluster of a directory, or works for the leader of another, until ctx ends, and returns the file that borgy is.
func runDaemon(ctx context.Context, dir string, umask int) (exe string, err error) {
	lock, err := runner.Lock(filepath.Join(dir, lockFile))
	if errors.Is(err, runner.ErrLocked) {
		return "", errors.New("borgy already runs here")
	} else if err != nil {
		return "", err
	}
	defer lock.Close()
	if exe, err = os.Executable(); err != nil {
		return "", err
	}
	// An upgrade changes the file, and not what leads to it.
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return "", err
	}
	dirs, socket := runner.Dirs(filepath.Join(dir, leader.JobsDir)), filepath.Join(dir, socketFile)
	local := &runner.Local{Command: runner.Command{Dirs: dirs, Exe: exe, Umask: umask}, Docker: runner.Docker{Dirs: dirs}, Version: release.Version(cli.Version)}
	config, err := worker.ReadConfig(dir)
	if err != nil {
		return "", err
	}
	if config != nil {
		return exe, worker.Run(ctx, dir, socket, config, local)
	}
	return exe, leader.Run(ctx, dir, socket, cli.Version, local)
}

// daemonArgs are the command that runs borgy in the foreground.
func daemonArgs(dir string) ([]string, error) {
	exe, err := os.Executable()
	return []string{exe, "--home", dir, "daemon", "run"}, err
}

// RunDaemonInstall has the machine start borgy, and keep it running: as you, or as root with sudo, and its jobs too.
// Again, it is how to have it get other variables, such as PATH, from this shell.
func RunDaemonInstall(ctx context.Context) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	if err := installDaemon(ctx, dir); err != nil {
		return err
	}
	_, err = fmt.Fprintln(cli.Stdout(ctx), "borgy runs, and the machine starts it")
	return err
}

func installDaemon(ctx context.Context, dir string) error {
	args, err := daemonArgs(dir)
	if err != nil {
		return err
	}
	if err := service.Check(); err != nil {
		return err
	}
	installed, same, err := service.Installed(args)
	if err != nil {
		return err
	}
	if installed && !same {
		return errors.New("the service is for another directory than " + dir + ": remove it first, with borgy daemon uninstall")
	}
	s := service.Service{Args: args, Log: filepath.Join(dir, logFile)}
	for _, name := range []string{"HOME", "PATH", "DOCKER_HOST", leader.ReleasesEnv} {
		if v, ok := os.LookupEnv(name); ok {
			s.Env = append(s.Env, name+"="+v)
		}
	}
	// One that a command started has the lock.
	if _, err := stopDaemon(ctx, dir); err != nil {
		return err
	}
	warning, err := service.Install(s)
	if err != nil {
		return err
	}
	err = poll(ctx, 30*time.Second, "it doesn't start", func() (bool, error) { return answers(dir), nil })
	if err != nil {
		return fmt.Errorf("%w: see borgy daemon logs%s", err, lastLine(dir))
	}
	if warning != "" {
		fmt.Fprintln(cli.Stderr(ctx), "borgy:", warning)
	}
	return nil
}

// RunDaemonUninstall stops borgy, and has the machine not start it anymore: its jobs go on, and its directory stays.
func RunDaemonUninstall(ctx context.Context) error {
	installed, _, err := service.Installed([]string{""})
	if err != nil {
		return err
	}
	if !installed {
		return errors.New("borgy isn't installed as a service")
	}
	return service.Uninstall()
}

// RunDaemonStatus says whether borgy runs, and fails if it doesn't.
func RunDaemonStatus(ctx context.Context) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	pid, err := runner.LockOwner(filepath.Join(dir, lockFile))
	if err != nil {
		return err
	}
	config, err := worker.ReadConfig(dir)
	if err != nil {
		return err
	}
	args, err := daemonArgs(dir)
	if err != nil {
		return err
	}
	_, same, err := service.Installed(args)
	if err != nil {
		return err
	}
	starts := "when a command needs it"
	if same {
		starts = "with the machine, or when a command needs it"
	}
	fmt.Fprintf(cli.Stdout(ctx), "directory: %s\nstarts: %s\n", dir, starts)
	switch {
	case pid == 0:
		return errors.New("it doesn't run")
	case !answers(dir):
		return fmt.Errorf("process %d runs, but doesn't answer", pid)
	}
	fmt.Fprintf(cli.Stdout(ctx), "runs: process %d\n", pid)
	if config == nil {
		return nil
	}
	c, err := connectLocal(ctx)
	if err != nil {
		return err
	}
	w, err := c.Worker(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(cli.Stdout(ctx), "works for: %s\nas: %s\nkey: %s\n", w.Leader, cmp.Or(w.Name, "-"), w.Key)
	if w.State != api.Online {
		return fmt.Errorf("%s: %s", w.State, w.Error)
	}
	return nil
}

type DaemonLogsArgs struct {
	// Show what comes too, until interrupted.
	//cli:alias=f
	Follow bool
}

// RunDaemonLogs shows what borgy logged.
func RunDaemonLogs(ctx context.Context, args DaemonLogsArgs) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	f, err := os.Open(filepath.Join(dir, logFile))
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if _, err := io.Copy(cli.Stdout(ctx), f); err != nil || !args.Follow {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// RunDaemonStop stops borgy: the jobs go on without it, and the next command starts it again.
func RunDaemonStop(ctx context.Context) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	ran, err := stopDaemon(ctx, dir)
	if err == nil && !ran {
		return errors.New("borgy doesn't run here")
	}
	return err
}

// RunDaemonRestart has borgy start again, such as after an upgrade: the jobs go on, and so does what runs it, such as a service, which sees the same process.
func RunDaemonRestart(ctx context.Context) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	pid, err := runner.LockOwner(filepath.Join(dir, lockFile))
	if err != nil {
		return err
	}
	if pid == 0 {
		return errors.New("borgy doesn't run here")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Only Linux says; the file may be another since.
	if runs, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil && strings.TrimSuffix(runs, " (deleted)") != exe {
		return fmt.Errorf("the borgy that runs is %s, and not %s: run borgy daemon stop, then borgy daemon install, or any command, with this one", strings.TrimSuffix(runs, " (deleted)"), exe)
	}
	socket := filepath.Join(dir, socketFile)
	// There may be none yet, if borgy is starting.
	var before time.Time
	if info, err := os.Stat(socket); err == nil {
		before = info.ModTime()
	}
	if err := syscall.Kill(pid, restartSignal); err != nil {
		return err
	}
	err = poll(ctx, 30*time.Second, "it doesn't start again", func() (bool, error) {
		now, err := os.Stat(socket)
		return err == nil && !now.ModTime().Equal(before) && answers(dir), nil
	})
	if err != nil {
		return fmt.Errorf("%w: see borgy daemon logs%s", err, lastLine(dir))
	}
	_, err = fmt.Fprintln(cli.Stdout(ctx), "borgy runs again")
	return err
}

// stopDaemon stops the daemon, and says whether there was one.
func stopDaemon(ctx context.Context, dir string) (ran bool, err error) {
	lock := filepath.Join(dir, lockFile)
	pid, err := runner.LockOwner(lock)
	if err != nil || pid == 0 {
		return false, err
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return true, err
	}
	return true, poll(ctx, 30*time.Second, "it still runs", func() (bool, error) {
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

// connectLocal returns a client of this machine's own leader, which its requests start if there is none.
func connectLocal(ctx context.Context) (*api.Client, error) {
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

// answers says whether a leader does.
func answers(dir string) bool {
	c, err := dial(dir)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// startLeader starts a leader in the background, in a session of its own, for it to outlive this command and its terminal.
// ended is closed if it ends meanwhile.
// If borgy is installed as a service, that is what it starts, and ended is nil.
func startLeader(dir string) (ended <-chan struct{}, err error) {
	args, err := daemonArgs(dir)
	if err != nil {
		return nil, err
	}
	if _, same, err := service.Installed(args); err != nil {
		return nil, err
	} else if same {
		return nil, service.Start()
	}
	log, err := os.OpenFile(filepath.Join(dir, logFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	cmd := exec.Command(args[0], args[1:]...)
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
