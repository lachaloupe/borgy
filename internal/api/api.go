// Package api is how the parts of borgy talk: in HTTP, with JSON, over any connection.
//
//	POST /v1/jobs             a job.Spec, for a job.Job
//	GET  /v1/jobs             ?all=true&label=NAME=VALUE, for some job.Job
//	POST /v1/jobs/{id}/stop   for the job.Job, once it ended
//	GET  /v1/jobs/{id}        for the job.Job
//	GET  /v1/jobs/{id}/logs   ?follow=true&stdout=0&stderr=0, for some Output, one per line
//	POST /v1/jobs/everywhere  a job.Spec, for a job.Job on each machine that could run it
//	POST /v1/jobs/{id}/exec     a stream.Exec, for a connection to a command in the job (see Open)
//	POST /v1/jobs/{id}/connect  a Connect, for a connection to one of its ports
//
//	GET  /v1/machines                      for some Machine
//	POST /v1/machines/invite               an Invite, for an Invited
//	POST /v1/machines/approve              an Approve, for the Machine
//	POST /v1/machines/{name}/capabilities  a Capabilities, for the Machine
//	POST /v1/machines/{name}/pause         for the Machine, which gets no more jobs
//	POST /v1/machines/{name}/resume        for the Machine
//	POST /v1/machines/{name}/remove        a Remove
//	POST /v1/machines/upgrade              an Upgrade, for an Upgrading
//
//	POST /v1/services                 a job.ServiceSpec, for the Service: a new one, or a change to the one of that name
//	GET  /v1/services                 for some Service
//	GET  /v1/services/{name}          for the Service
//	POST /v1/services/{name}/start
//	POST /v1/services/{name}/stop     and these, for the Service, once its job ended
//	POST /v1/services/{name}/restart
//	POST /v1/services/{name}/remove
//
//	GET  /v1/volumes                for some Volume
//	POST /v1/volumes/{name}/add     a VolumeAdd, for the Volume
//	POST /v1/volumes/{name}/remove  a VolumeRemove, for the Volume
//
//	GET  /v1/clients                for some ClientMachine
//	POST /v1/clients/invite         an Invite, for an Invited
//	POST /v1/clients/approve        a ClientApprove, for the ClientMachine
//	POST /v1/clients/{name}/remove
//	POST /v1/clients/join           a ClientHello, for the ClientMachine: only over the network
//
// A machine that works for a leader only answers GET /v1/worker, for a Worker.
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
	"time"

	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/stream"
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

// Output is some of a job's output, or what comes last: the job, only that it is the end, or why there is no more.
type Output struct {
	runner.Piece
	Job   *job.Job `json:"job,omitempty"`
	End   bool     `json:"end,omitempty"`
	Error string   `json:"error,omitempty"`
}

// Connect asks for a connection to one of a job's ports.
type Connect struct {
	Port int `json:"port"`
}

// Machine is a machine that runs jobs, or asks to.
type Machine struct {
	Name string `json:"name"`
	// Key is its key's fingerprint, or empty for the leader's own machine.
	Key   string       `json:"key,omitempty"`
	State MachineState `json:"state"`
	// Address is where it connects from.
	Address string `json:"address,omitempty"`
	// FreeCPU and FreeMem are what its jobs leave.
	CPU     int64 `json:"cpu"`
	FreeCPU int64 `json:"free_cpu"`
	Mem     int64 `json:"mem"`
	FreeMem int64 `json:"free_mem"`
	// Capabilities are those that borgy finds, and those that people add.
	Capabilities []string `json:"capabilities"`
	// FreeGPU is how many of its GPUs no job has.
	GPUs    []runner.GPU `json:"gpus,omitempty"`
	FreeGPU int          `json:"free_gpu,omitempty"`
	// Paused is whether it gets no more jobs.
	Paused bool `json:"paused,omitempty"`
	// Version is that of its borgy, and Next the one that it is being upgraded to.
	Version string `json:"version,omitempty"`
	Next    string `json:"next,omitempty"`
	// Problem is why it couldn't be upgraded, if so.
	Problem string `json:"problem,omitempty"`
}

// Service is a service, and how it is doing.
type Service struct {
	Service job.Service `json:"service"`
	// State is its job's, or offline, stopping, restarting while it waits to start another, or stopped.
	State string `json:"state"`
	// Problem is what is in its way, if anything.
	Problem string `json:"problem,omitempty"`
	// Job is its job, or the last, if there is any.
	Job *job.Job `json:"job,omitempty"`
}

// Volume is a directory that a machine has under a name.
type Volume struct {
	Name    string `json:"name"`
	Machine string `json:"machine"`
	Dir     string `json:"dir"`
}

// VolumeAdd has a machine have a volume.
type VolumeAdd struct {
	// Machine is its name, or empty for the leader's.
	Machine string `json:"machine,omitempty"`
	// Dir is the directory, or empty for one that borgy makes.
	Dir string `json:"dir,omitempty"`
}

// VolumeRemove has a machine have a volume no more: its files stay.
type VolumeRemove struct {
	// Machine is its name, or empty for the only one that has the volume.
	Machine string `json:"machine,omitempty"`
}

// MachineState is where a machine is at.
type MachineState string

const (
	Online  MachineState = "online"
	Offline MachineState = "offline"
	// Pending is for a machine that nobody approved.
	Pending MachineState = "pending"
)

// Invite asks for a command that has a machine join.
type Invite struct {
	// Name is the machine's, or empty for its own.
	Name string `json:"name,omitempty"`
	// Address is where the machine finds the leader: by default, that of the leader's network.
	Address string `json:"address,omitempty"`
	// Listen is the leader's IP address to listen on, and Port the port: by default, where it did, or 2017 on all of its addresses, as :: also says.
	Listen string `json:"listen,omitempty"`
	Port   int    `json:"port,omitempty"`
}

// Invited has the command, which works once.
type Invited struct {
	Command string `json:"command"`
	// Address, Key and Token are what the command joins with.
	Address string    `json:"address"`
	Key     string    `json:"key"`
	Token   string    `json:"token"`
	Expires time.Time `json:"expires"`
	// Cluster is a name for the leader's cluster.
	Cluster string `json:"cluster"`
}

// ClientMachine is a machine whose commands may go to the cluster.
type ClientMachine struct {
	Name  string    `json:"name"`
	Key   string    `json:"key"`
	Added time.Time `json:"added"`
}

// ClientApprove has a machine be a client.
type ClientApprove struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// ClientHello has the machine that sends it be a client, if someone invited it.
type ClientHello struct {
	Name  string `json:"name"`
	Token string `json:"token"`
}

// Approve approves a machine that asks to join.
type Approve struct {
	// Machine is its name, or the start of its key.
	Machine string `json:"machine"`
	// Name is another name for it.
	Name string `json:"name,omitempty"`
}

// Capabilities changes those that people gave to a machine.
type Capabilities struct {
	Add    []string `json:"add,omitempty"`
	Remove []string `json:"remove,omitempty"`
}

// Upgrade has machines run the leader's version of borgy.
type Upgrade struct {
	// Machine is one, or empty for all.
	Machine string `json:"machine,omitempty"`
	// Automatic, if it is there, has the leader do it by itself from now on, or not, rather than now.
	Automatic *bool `json:"automatic,omitempty"`
}

// Upgrading is what machines are upgraded to.
type Upgrading struct {
	Version   string `json:"version"`
	Automatic bool   `json:"automatic"`
	// Machines are those that have yet to be.
	Machines []string `json:"machines"`
}

// Remove removes a machine.
type Remove struct {
	// Force has its jobs be lost, if it has some.
	Force bool `json:"force,omitempty"`
}

// Worker is how a machine that works for a leader is doing.
type Worker struct {
	Leader string `json:"leader"`
	// Key is the machine's, and Name what the leader calls it.
	Key  string `json:"key"`
	Name string `json:"name,omitempty"`
	// State is Online, Pending, or Offline, and Error why.
	State MachineState `json:"state"`
	Error string       `json:"error,omitempty"`
}

// Client asks a leader.
type Client struct {
	http http.Client
	dial func(context.Context) (net.Conn, error)
}

// NewClient returns a client that calls dial for each request, and returns its errors as they are.
func NewClient(dial func(context.Context) (net.Conn, error)) *Client {
	return &Client{http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		DisableKeepAlives: true,
	}}, dial}
}

// NewClientOn returns a client that uses t.
func NewClientOn(t http.RoundTripper) *Client { return &Client{http: http.Client{Transport: t}} }

// Submit submits a job.
func (c *Client) Submit(ctx context.Context, spec job.Spec) (j job.Job, err error) {
	return j, c.Call(ctx, "POST", "/v1/jobs", spec, &j)
}

// SubmitEverywhere submits a job for each machine that could run it.
func (c *Client) SubmitEverywhere(ctx context.Context, spec job.Spec) (jobs []job.Job, err error) {
	return jobs, c.Call(ctx, "POST", "/v1/jobs/everywhere", spec, &jobs)
}

// Machines returns the machines, the leader's first and those that wait for approval last.
func (c *Client) Machines(ctx context.Context) (machines []Machine, err error) {
	return machines, c.Call(ctx, "GET", "/v1/machines", nil, &machines)
}

// Invite returns a command that has a machine join.
func (c *Client) Invite(ctx context.Context, p Invite) (i Invited, err error) {
	return i, c.Call(ctx, "POST", "/v1/machines/invite", p, &i)
}

// Approve approves a machine.
func (c *Client) Approve(ctx context.Context, p Approve) (m Machine, err error) {
	return m, c.Call(ctx, "POST", "/v1/machines/approve", p, &m)
}

// SetCapabilities changes a machine's capabilities.
func (c *Client) SetCapabilities(ctx context.Context, name string, p Capabilities) (m Machine, err error) {
	return m, c.Call(ctx, "POST", "/v1/machines/"+url.PathEscape(name)+"/capabilities", p, &m)
}

// UpgradeMachines has machines run the leader's version of borgy, one at a time.
func (c *Client) UpgradeMachines(ctx context.Context, p Upgrade) (u Upgrading, err error) {
	return u, c.Call(ctx, "POST", "/v1/machines/upgrade", p, &u)
}

// PauseMachine has a machine get no more jobs, or some again.
func (c *Client) PauseMachine(ctx context.Context, name string, paused bool) (m Machine, err error) {
	action := "/resume"
	if paused {
		action = "/pause"
	}
	return m, c.Call(ctx, "POST", "/v1/machines/"+url.PathEscape(name)+action, nil, &m)
}

// RemoveMachine removes a machine.
func (c *Client) RemoveMachine(ctx context.Context, name string, p Remove) error {
	return c.Call(ctx, "POST", "/v1/machines/"+url.PathEscape(name)+"/remove", p, nil)
}

// RunService has a service be as spec says.
func (c *Client) RunService(ctx context.Context, spec job.ServiceSpec) (s Service, err error) {
	return s, c.Call(ctx, "POST", "/v1/services", spec, &s)
}

// Services returns the services, by name.
func (c *Client) Services(ctx context.Context) (services []Service, err error) {
	return services, c.Call(ctx, "GET", "/v1/services", nil, &services)
}

// Service returns a service.
func (c *Client) Service(ctx context.Context, name string) (s Service, err error) {
	return s, c.Call(ctx, "GET", "/v1/services/"+url.PathEscape(name), nil, &s)
}

// ChangeService does an action on a service: start, stop, restart or remove.
func (c *Client) ChangeService(ctx context.Context, name, action string) (s Service, err error) {
	return s, c.Call(ctx, "POST", "/v1/services/"+url.PathEscape(name)+"/"+action, nil, &s)
}

// Volumes returns the machines' volumes, by name.
func (c *Client) Volumes(ctx context.Context) (volumes []Volume, err error) {
	return volumes, c.Call(ctx, "GET", "/v1/volumes", nil, &volumes)
}

// AddVolume has a machine have a volume.
func (c *Client) AddVolume(ctx context.Context, name string, p VolumeAdd) (v Volume, err error) {
	return v, c.Call(ctx, "POST", "/v1/volumes/"+url.PathEscape(name)+"/add", p, &v)
}

// RemoveVolume has a machine have a volume no more.
func (c *Client) RemoveVolume(ctx context.Context, name string, p VolumeRemove) (v Volume, err error) {
	return v, c.Call(ctx, "POST", "/v1/volumes/"+url.PathEscape(name)+"/remove", p, &v)
}

// Clients returns the machines whose commands may go to the cluster.
func (c *Client) Clients(ctx context.Context) (clients []ClientMachine, err error) {
	return clients, c.Call(ctx, "GET", "/v1/clients", nil, &clients)
}

// InviteClient returns a command that has a machine's commands go to the cluster.
func (c *Client) InviteClient(ctx context.Context, p Invite) (i Invited, err error) {
	return i, c.Call(ctx, "POST", "/v1/clients/invite", p, &i)
}

// ApproveClient has a machine be a client.
func (c *Client) ApproveClient(ctx context.Context, p ClientApprove) (m ClientMachine, err error) {
	return m, c.Call(ctx, "POST", "/v1/clients/approve", p, &m)
}

// RemoveClient has a machine not be a client anymore.
func (c *Client) RemoveClient(ctx context.Context, name string) error {
	return c.Call(ctx, "POST", "/v1/clients/"+url.PathEscape(name)+"/remove", nil, nil)
}

// JoinAsClient has this machine be a client.
func (c *Client) JoinAsClient(ctx context.Context, p ClientHello) (m ClientMachine, err error) {
	return m, c.Call(ctx, "POST", "/v1/clients/join", p, &m)
}

// Worker says how a machine that works for a leader is doing.
func (c *Client) Worker(ctx context.Context) (w Worker, err error) {
	return w, c.Call(ctx, "GET", "/v1/worker", nil, &w)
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

// Exec runs a command in a job, and returns a connection to it, in stream's Input and Output.
func (c *Client) Exec(ctx context.Context, id string, e stream.Exec) (stream.Conn, error) {
	path, err := jobPath(id)
	if err != nil {
		return nil, err
	}
	return c.Open(ctx, path+"/exec", e)
}

// Connect connects to one of a job's ports.
func (c *Client) Connect(ctx context.Context, id string, port int) (stream.Conn, error) {
	path, err := jobPath(id)
	if err != nil {
		return nil, err
	}
	return c.Open(ctx, path+"/connect", Connect{port})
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
		case o.Job != nil || o.End:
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
