package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/stream"
)

// hangup is how long a command has to end once its client went away.
const hangup = 2 * time.Second

// halfOpen is how long a port may say nothing, once its client said all that it had to: nothing tells one that waits from one that went away.
const halfOpen = 5 * time.Minute

// Exec runs a command as the job's: with its variables, in its directory, and until it ends.
func (c *Command) Exec(ctx context.Context, j job.Job, e stream.Exec) (stream.Conn, error) {
	data, err := os.ReadFile(c.Dirs.path(j, shimSpec))
	if err != nil {
		return nil, err
	}
	var s shimJob
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	// The shell finds the command in the job's PATH.
	script := fmt.Sprintf(`umask %o; if [ $# = 0 ]; then exec "${SHELL:-/bin/sh}"; fi; exec "$@"`, c.Umask)
	cmd := exec.Command("/bin/sh", append([]string{"-c", script, "sh"}, e.Command...)...)
	cmd.Env, cmd.Dir = slices.Clone(s.Env), s.Dir
	if e.Terminal != "" {
		cmd.Env = append(cmd.Env, "TERM="+e.Terminal)
	}
	return serve(ctx, cmd, e, func(ctx context.Context) error { return c.Wait(ctx, j) })
}

// Exec runs a command in the job's container.
func (d *Docker) Exec(ctx context.Context, j job.Job, e stream.Exec) (stream.Conn, error) {
	args := []string{"container", "exec", "--interactive"}
	if e.Terminal != "" {
		args = append(args, "--tty", "--env", "TERM="+e.Terminal)
	}
	command := e.Command
	if len(command) == 0 {
		command = []string{"/bin/sh", "-c", "if command -v bash >/dev/null; then exec bash; fi; exec sh"}
	}
	// Docker ends it with the container.
	return serve(ctx, exec.Command("docker", append(append(args, d.name(j)), command...)...), e, func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	})
}

type closer struct {
	stream.Conn
	close func()
}

func (c *closer) Close() error {
	c.close()
	return c.Conn.Close()
}

// serve starts a command, and returns a connection to it, in stream's Input and Output.
// The command ends once the connection does, ctx, or until.
func serve(ctx context.Context, cmd *exec.Cmd, e stream.Exec, until func(context.Context) error) (stream.Conn, error) {
	var stdin io.WriteCloser
	var terminal *os.File
	var outputs [2]io.Reader
	if e.Terminal != "" {
		var err error
		if terminal, err = pty.StartWithSize(cmd, &pty.Winsize{Rows: e.Rows, Cols: e.Cols}); err != nil {
			return nil, err
		}
		stdin, outputs[0] = terminal, terminal
	} else {
		// Files of its own, and not what cmd.Wait would wait for, to end what the command leaves running before the end of its output.
		var ends [3][2]*os.File
		done := func(side int) {
			for _, e := range ends {
				if e[side] != nil {
					e[side].Close()
				}
			}
		}
		for i := range ends {
			r, w, err := os.Pipe()
			if err != nil {
				done(0)
				done(1)
				return nil, err
			}
			ends[i] = [2]*os.File{r, w}
			if i == 0 {
				ends[i] = [2]*os.File{w, r}
			}
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = ends[0][1], ends[1][1], ends[2][1]
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		err := cmd.Start()
		done(1)
		if err != nil {
			done(0)
			return nil, err
		}
		stdin, outputs[0], outputs[1] = ends[0][0], ends[1][0], ends[2][0]
	}
	theirs, ours := stream.Pipe()
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		until(ctx)
		cancel()
	}()

	exited := make(chan struct{})
	go func() {
		select {
		case <-exited:
			return
		case <-ctx.Done():
		}
		syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
		select {
		case <-exited:
		case <-time.After(hangup):
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}()
	go func() {
		// It returns once the client goes away, which the end of its input isn't.
		input(ours, stdin, terminal)
		cancel()
	}()
	go func() {
		defer ours.Close()
		defer cancel()
		out := output{to: json.NewEncoder(ours)}
		var copied sync.WaitGroup
		copied.Go(func() { out.copy(outputs[0], func(p []byte) stream.Output { return stream.Output{Stdout: p} }) })
		if outputs[1] != nil {
			copied.Go(func() { out.copy(outputs[1], func(p []byte) stream.Output { return stream.Output{Stderr: p} }) })
		}
		cmd.Wait()
		// What the command left running ends with it, as for a job: the output would have no end.
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		close(exited)
		copied.Wait()
		stdin.Close()
		for _, r := range outputs {
			if c, ok := r.(io.Closer); ok {
				c.Close()
			}
		}
		code := exitCode(cmd.ProcessState)
		out.send(stream.Output{Exit: &code})
	}()
	return &closer{theirs, cancel}, nil
}

// input gives the command what comes, and the terminal its size, until the connection ends.
func input(from io.Reader, stdin io.WriteCloser, terminal *os.File) {
	lines := json.NewDecoder(from)
	for {
		var i stream.Input
		if err := lines.Decode(&i); err != nil {
			return
		}
		if len(i.Stdin) > 0 {
			// The command may read no more of it, and go on.
			stdin.Write(i.Stdin)
		}
		if terminal != nil && i.Rows > 0 && i.Cols > 0 {
			pty.Setsize(terminal, &pty.Winsize{Rows: i.Rows, Cols: i.Cols})
		}
		if i.End && terminal != nil {
			stdin.Write([]byte{4}) // Ctrl-D
		} else if i.End {
			stdin.Close()
		}
	}
}

// output sends what the command writes, in the order that it comes.
type output struct {
	mu sync.Mutex
	to *json.Encoder
}

func (o *output) send(s stream.Output) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.to.Encode(s)
}

func (o *output) copy(r io.Reader, as func([]byte) stream.Output) {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 && o.send(as(buf[:n])) != nil {
			return
		}
		if err != nil {
			return
		}
	}
}

// exitCode is how a process ended, as a shell says it.
func exitCode(s *os.ProcessState) int {
	if w, ok := s.Sys().(syscall.WaitStatus); ok && w.Signaled() {
		return 128 + int(w.Signal())
	}
	return s.ExitCode()
}

// Dial connects to a port of the machine, where the job listens if it does: nothing sets a command apart from the others.
func (c *Command) Dial(ctx context.Context, _ job.Job, port int) (stream.Conn, error) {
	return dial(ctx, "localhost", port)
}

// Dial connects to a port of the job's container.
func (d *Docker) Dial(ctx context.Context, j job.Job, port int) (stream.Conn, error) {
	out, err := docker(ctx, "container", "inspect", "--format", "{{json .NetworkSettings.Networks}}", d.name(j))
	if err != nil {
		return nil, d.reason(ctx, err)
	}
	var networks map[string]struct{ IPAddress string }
	if err := json.Unmarshal([]byte(out), &networks); err != nil {
		return nil, err
	}
	for _, n := range networks {
		if n.IPAddress != "" {
			return dial(ctx, n.IPAddress, port)
		}
	}
	return nil, errors.New("the job's container has no address")
}

func dial(ctx context.Context, host string, port int) (stream.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := new(net.Dialer).DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("the job doesn't answer: %w", err)
	}
	return &tcp{TCPConn: c.(*net.TCPConn)}, nil
}

// tcp is a connection that doesn't stay half open for ever.
type tcp struct {
	*net.TCPConn
	mu   sync.Mutex
	half bool
}

func (t *tcp) CloseWrite() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.half = true
	return errors.Join(t.TCPConn.CloseWrite(), t.SetReadDeadline(time.Now().Add(halfOpen)))
}

func (t *tcp) Read(p []byte) (int, error) {
	n, err := t.TCPConn.Read(p)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.half {
		t.SetReadDeadline(time.Now().Add(halfOpen))
	}
	return n, err
}

// WriteTo hides TCPConn's, which reads without Read.
func (t *tcp) WriteTo(w io.Writer) (int64, error) { return io.Copy(w, struct{ io.Reader }{t}) }

func (l *Local) Exec(ctx context.Context, j job.Job, e stream.Exec) (stream.Conn, error) {
	return l.of(j).Exec(ctx, j, e)
}

func (l *Local) Dial(ctx context.Context, j job.Job, port int) (stream.Conn, error) {
	return l.of(j).Dial(ctx, j, port)
}
