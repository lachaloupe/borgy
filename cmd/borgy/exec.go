package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/stream"
	"github.com/lachaloupe/cli"
	"golang.org/x/term"
)

type JobExecArgs struct {
	// Job, by its ID or the start of it.
	//cli:arg
	//cli:required
	ID string

	// Command to run, and its arguments: a shell by default.
	//cli:rest
	Command []string
}

// RunJobExec runs a command in a job that runs: in its container, or its directory, with its variables.
// It gets this command's input, and a terminal if this command has one, and ends with the job.
func RunJobExec(ctx context.Context, args JobExecArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	e := stream.Exec{Command: args.Command}
	stdin, in := cli.Stdin(ctx).(*os.File)
	stdout, out := cli.Stdout(ctx).(*os.File)
	terminal := in && out && term.IsTerminal(int(stdin.Fd())) && term.IsTerminal(int(stdout.Fd()))
	size := func() (rows, cols uint16) {
		width, height, err := term.GetSize(int(stdout.Fd()))
		if err != nil {
			return 0, 0
		}
		return uint16(height), uint16(width)
	}
	if terminal {
		e.Terminal = cmp.Or(os.Getenv("TERM"), "xterm")
		e.Rows, e.Cols = size()
	}
	conn, err := c.Exec(ctx, args.ID, e)
	if err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	restore := func() {}
	if terminal {
		state, err := term.MakeRaw(int(stdin.Fd()))
		if err != nil {
			return err
		}
		restore = func() { term.Restore(int(stdin.Fd()), state) }
		defer restore()
	}

	var mu sync.Mutex
	lines := json.NewEncoder(conn)
	send := func(i stream.Input) error {
		mu.Lock()
		defer mu.Unlock()
		return lines.Encode(i)
	}
	if terminal {
		resized := make(chan os.Signal, 1)
		signal.Notify(resized, syscall.SIGWINCH)
		defer signal.Stop(resized)
		go func() {
			for range resized {
				rows, cols := size()
				send(stream.Input{Rows: rows, Cols: cols})
			}
		}()
	}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := cli.Stdin(ctx).Read(buf)
			if n > 0 && send(stream.Input{Stdin: buf[:n]}) != nil {
				return
			}
			if err != nil {
				send(stream.Input{End: true})
				return
			}
		}
	}()
	code, err := show(ctx, conn)
	restore()
	if ctx.Err() != nil {
		exit(130)
		return nil
	} else if err != nil {
		return err
	}
	if code != 0 {
		exit(code)
	}
	return nil
}

// show shows what a command writes, and returns its exit code.
func show(ctx context.Context, conn io.Reader) (int, error) {
	lines := json.NewDecoder(conn)
	for {
		var o stream.Output
		if err := lines.Decode(&o); errors.Is(err, io.EOF) {
			return 0, errors.New("the connection to the job ended")
		} else if err != nil {
			return 0, fmt.Errorf("the connection to the job ended: %w", err)
		}
		if o.Exit != nil {
			return *o.Exit, nil
		}
		if _, err := cli.Stdout(ctx).Write(o.Stdout); err != nil {
			return 0, err
		}
		if _, err := cli.Stderr(ctx).Write(o.Stderr); err != nil {
			return 0, err
		}
	}
}

type JobPortForwardArgs struct {
	// Job, by its ID or the start of it.
	//cli:arg
	//cli:required
	ID string

	// Ports of the job: 80 for the same here, 8080:80 for 8080 here, or :80 for any that is free here.
	//cli:arg
	//cli:required
	Ports []string
}

// ports reads PORT, HERE:PORT or :PORT.
func ports(s string) (here, there int, err error) {
	a, b, two := strings.Cut(s, ":")
	if !two {
		b = a
	}
	there, err = strconv.Atoi(b)
	if err == nil && a != "" {
		here, err = strconv.Atoi(a)
	}
	if err != nil || there < 1 || there > 65535 || here < 0 || here > 65535 {
		return 0, 0, fmt.Errorf("%q isn't a port, such as 80, 8080:80 or :80", s)
	}
	return here, there, nil
}

// RunJobPortForward has ports of this machine, which only it can reach, lead to a job's, until it is interrupted or the job ends.
func RunJobPortForward(ctx context.Context, args JobPortForwardArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	j, err := c.Get(ctx, args.ID)
	if err != nil {
		return err
	}
	if j.State != job.Running {
		return fmt.Errorf("job %s doesn't run: it is %s", j.ID, j.State)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	for _, p := range args.Ports {
		here, there, err := ports(p)
		if err != nil {
			return err
		}
		ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(here)))
		if err != nil {
			return err
		}
		defer ln.Close()
		fmt.Fprintf(cli.Stdout(ctx), "%s leads to port %d of job %s\n", ln.Addr(), there, j.ID)
		go func() { cancel(forward(ctx, c, ln, j.ID, there)) }()
	}
	// The job's end says itself.
	go func() {
		ended, err := waitEnd(ctx, c, j.ID)
		if err == nil {
			err = fmt.Errorf("job %s ended: it %s", ended.ID, outcome(ended))
		}
		cancel(err)
	}()
	<-ctx.Done()
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// waitEnd waits for a job to end.
func waitEnd(ctx context.Context, c *api.Client, id string) (job.Job, error) {
	p := api.Logs{Follow: true, Stdout: 1 << 62, Stderr: 1 << 62}
	for {
		j, err := c.Logs(ctx, id, p, func(api.Output) error { return nil })
		if err == nil || ctx.Err() != nil {
			return j, err
		}
		if final(err) {
			return j, err
		}
	}
}

// forward has each connection to ln go to the job's port.
func forward(ctx context.Context, c *api.Client, ln net.Listener, id string, port int) error {
	for {
		here, err := ln.Accept()
		if err != nil {
			return err
		}
		go func() {
			there, err := c.Connect(ctx, id, port)
			if err != nil {
				here.Close()
				if ctx.Err() == nil {
					fmt.Fprintf(cli.Stderr(ctx), "borgy: port %d: %v\n", port, err)
				}
				return
			}
			stream.Splice(ctx, here.(*net.TCPConn), there)
		}()
	}
}
