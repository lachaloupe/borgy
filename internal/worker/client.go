package worker

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/stream"
)

// Client is a leader's side of a worker: it runs jobs there, and copies their output here as it comes.
type Client struct {
	api  *api.Client
	dirs runner.Dirs
}

// NewClient returns the client of the worker that t reaches.
func NewClient(t http.RoundTripper, dirs runner.Dirs) *Client {
	return &Client{api.NewClientOn(t), dirs}
}

// problem tells what the worker says of a job from what says nothing of it.
func problem(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	if e, ok := errors.AsType[api.Error](err); ok && e.Status != http.StatusServiceUnavailable {
		return err
	}
	return fmt.Errorf("the machine is %w: %w", runner.ErrUnavailable, err)
}

func (c *Client) call(ctx context.Context, what string, params, result any) error {
	return problem(ctx, c.api.Call(ctx, "POST", "/v1/"+what, params, result))
}

// Info asks what the machine has.
func (c *Client) Info(ctx context.Context) (i runner.Info, err error) {
	return i, c.call(ctx, "info", struct{}{}, &i)
}

func (c *Client) Start(ctx context.Context, j job.Job) error { return c.call(ctx, "start", j, nil) }

func (c *Client) Status(ctx context.Context, j job.Job) (s runner.Status, err error) {
	return s, c.call(ctx, "status", j, &s)
}

// Wait copies the output until the job ends.
func (c *Client) Wait(ctx context.Context, j job.Job) error {
	copying, cancel := context.WithCancel(ctx)
	copied := make(chan error, 1)
	go func() { copied <- c.output(copying, j, true) }()
	waited := make(chan error, 1)
	go func() { waited <- c.call(copying, "wait", j, nil) }()
	defer func() {
		cancel()
		// Nothing else may write to the files after.
		if copied != nil {
			<-copied
		}
		if waited != nil {
			<-waited
		}
	}()
	select {
	case err := <-waited:
		waited = nil
		return err
	case err := <-copied:
		copied = nil
		return err
	}
}

func (c *Client) Stop(ctx context.Context, j job.Job) error { return c.call(ctx, "stop", j, nil) }

// Collect copies what is left of the output.
func (c *Client) Collect(ctx context.Context, j job.Job) error {
	if err := c.call(ctx, "collect", j, nil); err != nil {
		return err
	}
	return c.output(ctx, j, false)
}

// Remove removes all that the machine has of the job, as its output is here.
func (c *Client) Remove(ctx context.Context, j job.Job) error { return c.call(ctx, "remove", j, nil) }

// Exec runs a command in a job there.
func (c *Client) Exec(ctx context.Context, j job.Job, e stream.Exec) (stream.Conn, error) {
	conn, err := c.api.OpenHTTP2(ctx, "/v1/exec", execParams{j, e})
	return conn, problem(ctx, err)
}

// Dial connects to a port of a job there.
func (c *Client) Dial(ctx context.Context, j job.Job, port int) (stream.Conn, error) {
	conn, err := c.api.OpenHTTP2(ctx, "/v1/dial", dialParams{j, port})
	return conn, problem(ctx, err)
}

func (c *Client) output(ctx context.Context, j job.Job, follow bool) error {
	files, err := c.dirs.Append(j)
	if err != nil {
		// Such as a disk that is full: the machine keeps the output until there is room for it.
		return fmt.Errorf("the leader's disk is %w: %w", runner.ErrUnavailable, err)
	}
	defer files[0].Close()
	defer files[1].Close()
	_, err = c.api.Stream(ctx, "POST", "/v1/output", outputParams{j, files[0].Size, files[1].Size, follow}, func(o api.Output) error {
		err := errors.Join(files[0].Skip(o.StdoutGone), files[1].Skip(o.StderrGone))
		_, err1 := files[0].Write(o.Stdout)
		_, err2 := files[1].Write(o.Stderr)
		return errors.Join(err, err1, err2)
	})
	return problem(ctx, err)
}
