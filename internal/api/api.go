// Package api is how the parts of borgy talk: in HTTP, with JSON, over any connection.
//
//	POST /v1/jobs             a job.Spec, for a job.Job
//	GET  /v1/jobs             ?all=true&label=NAME=VALUE, for some job.Job
//	POST /v1/jobs/{id}/stop   for the job.Job, once it ended
//	GET  /v1/jobs/{id}        for the job.Job
//	GET  /v1/jobs/{id}/logs   ?follow=true&stdout=0&stderr=0, for some Output, one per line
//
// The start of a job's ID is enough, if no other has the same.
// An answer other than 200 is an Error.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
)

// Error is the other side's answer that it can't, as opposed to a connection that fails.
type Error struct {
	Status  int    `json:"-"`
	Message string `json:"error"`
}

func (e Error) Error() string { return e.Message }

// Logs asks for a job's output.
type Logs struct {
	// Follow asks for what comes too, until the job ends.
	Follow bool
	// Stdout and Stderr are how many bytes of each to skip.
	Stdout, Stderr int64
}

// Output is some of a job's output, or what comes last: the job, or why there is no more.
type Output struct {
	runner.Piece
	Job   *job.Job `json:"job,omitempty"`
	Error string   `json:"error,omitempty"`
}

// Client asks a leader.
type Client struct{ http http.Client }

// NewClient returns a client that calls dial for each request, and returns its errors as they are.
func NewClient(dial func(context.Context) (net.Conn, error)) *Client {
	return &Client{http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		DisableKeepAlives: true,
	}}}
}

// Submit submits a job.
func (c *Client) Submit(ctx context.Context, spec job.Spec) (j job.Job, err error) {
	return j, c.Call(ctx, "POST", "/v1/jobs", spec, &j)
}

// List returns the jobs that haven't ended, or all of them, that have the labels (see job.Spec's Has), the oldest first.
func (c *Client) List(ctx context.Context, all bool, labels []string) (jobs []job.Job, err error) {
	q := url.Values{"all": {strconv.FormatBool(all)}, "label": labels}
	return jobs, c.Call(ctx, "GET", "/v1/jobs?"+q.Encode(), nil, &jobs)
}

// Get returns a job.
func (c *Client) Get(ctx context.Context, id string) (j job.Job, err error) {
	path, err := jobPath(id)
	if err != nil {
		return j, err
	}
	return j, c.Call(ctx, "GET", path, nil, &j)
}

// Stop stops a job, and returns it once it ended.
func (c *Client) Stop(ctx context.Context, id string) (j job.Job, err error) {
	path, err := jobPath(id)
	if err != nil {
		return j, err
	}
	return j, c.Call(ctx, "POST", path+"/stop", nil, &j)
}

// Logs gives a job's output to output, and returns the job.
func (c *Client) Logs(ctx context.Context, id string, p Logs, output func(Output) error) (j job.Job, err error) {
	path, err := jobPath(id)
	if err != nil {
		return j, err
	}
	q := url.Values{
		"follow": {strconv.FormatBool(p.Follow)},
		"stdout": {strconv.FormatInt(p.Stdout, 10)},
		"stderr": {strconv.FormatInt(p.Stderr, 10)},
	}
	last, err := c.Stream(ctx, "GET", path+"/logs?"+q.Encode(), nil, output)
	if err == nil && last.Job != nil {
		j = *last.Job
	}
	return j, err
}

// Stream makes a request that Stream answers, gives what comes to output, and returns the last of it.
func (c *Client) Stream(ctx context.Context, method, path string, params any, output func(Output) error) (last Output, err error) {
	body, err := c.do(ctx, method, path, params)
	if err != nil {
		return last, err
	}
	defer body.Close()
	lines := json.NewDecoder(body)
	for {
		var o Output
		if err := decode(ctx, lines, &o); err != nil {
			return last, err
		}
		switch {
		case o.Error != "":
			return last, Error{http.StatusOK, o.Error}
		case o.Job != nil:
			return o, nil
		}
		if err := output(o); err != nil {
			return last, err
		}
	}
}

// jobPath is the path of a job, whose ID can't have it lead elsewhere.
func jobPath(id string) (string, error) {
	if id == "" || strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return "", Error{http.StatusNotFound, "no such job: " + strconv.Quote(id)}
	}
	return "/v1/jobs/" + id, nil
}

// Call makes a request, and stores its answer in result, if not nil.
func (c *Client) Call(ctx context.Context, method, path string, params, result any) error {
	body, err := c.do(ctx, method, path, params)
	if err != nil {
		return err
	}
	defer body.Close()
	if result == nil {
		return nil
	}
	return decode(ctx, json.NewDecoder(body), result)
}

func decode(ctx context.Context, d *json.Decoder, v any) error {
	err := d.Decode(v)
	switch {
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, io.EOF):
		return io.ErrUnexpectedEOF
	}
	return err
}

// do makes a request, and returns the body of its answer, if it isn't an Error.
func (c *Client) do(ctx context.Context, method, path string, params any) (io.ReadCloser, error) {
	var body io.Reader
	if params != nil {
		data, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://borgy"+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if ctx.Err() != nil {
		if err == nil {
			resp.Body.Close()
		}
		return nil, ctx.Err()
	} else if err != nil {
		return nil, unwrap(err)
	}
	if resp.StatusCode == http.StatusOK {
		return resp.Body, nil
	}
	return nil, problem(resp)
}

// unwrap leaves out which request it was, which says nothing to people.
func unwrap(err error) error {
	if e, ok := errors.AsType[*url.Error](err); ok {
		return e.Err
	}
	return err
}

// problem is the Error in an answer.
func problem(resp *http.Response) error {
	defer resp.Body.Close()
	e := Error{Status: resp.StatusCode}
	text, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if json.Unmarshal(text, &e) != nil || e.Message == "" {
		// It may come from a proxy.
		e.Message = strings.TrimSpace(resp.Status + ": " + string(text))
	}
	return e
}
