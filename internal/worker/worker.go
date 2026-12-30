// Package worker has a machine run jobs for a leader on another.
//
// The worker connects to the leader, as nothing may be able to connect to it: each checks the other's key.
// The leader then makes requests on that connection, in HTTP/2, for many at once: it decides, and the worker only knows of the jobs that it is asked about.
// Jobs go on while there is no connection, and the leader asks what became of them once there is one.
package worker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/identity"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/stream"
)

// Files of a machine's directory.
const (
	KeyFile    = "key.pem"
	configFile = "worker.json"
)

const (
	// Protocol is what a connection is upgraded to.
	Protocol = "borgy-worker"
	// NameHeader is what the leader calls the machine, and ClusterHeader its cluster's ID.
	NameHeader    = "Borgy-Machine"
	ClusterHeader = "Borgy-Cluster"
	// dead is how long each side waits before it checks that the other is there, and then for its answer.
	dead = 10 * time.Second
	// retry is how long a worker waits before it connects again.
	retry = 3 * time.Second
)

// HTTP2 is how both sides speak HTTP/2.
var HTTP2 = &http.HTTP2Config{
	MaxConcurrentStreams:        10000,
	StrictMaxConcurrentRequests: true,
	SendPingTimeout:             dead,
	PingTimeout:                 dead,
	WriteByteTimeout:            2 * dead,
}

// received is HTTP2 for the worker: a job that doesn't read what is sent to it holds up to 1 MB, and must leave room for the leader's other requests.
func received() *http.HTTP2Config {
	c := *HTTP2
	c.MaxReceiveBufferPerStream, c.MaxReceiveBufferPerConnection = 1<<20, 1<<30
	return &c
}

// Protocols are HTTP/2 only, as is.
func Protocols() *http.Protocols {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	return p
}

// Config is which leader a machine works for.
type Config struct {
	// Address is the leader's, and Key its key's fingerprint.
	Address string `json:"address"`
	Key     string `json:"key"`
	// Token approves the machine, once.
	Token string `json:"token,omitempty"`
}

// ReadConfig returns the config in the directory home, or nil if its machine works for no leader.
func ReadConfig(home string) (*Config, error) {
	data, err := os.ReadFile(filepath.Join(home, configFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var c Config
	return &c, json.Unmarshal(data, &c)
}

// Write writes the config in the directory home.
func (c *Config) Write(home string) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	path := filepath.Join(home, configFile)
	if err := os.WriteFile(path+".tmp", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// RemoveConfig has the machine work for no leader.
func RemoveConfig(home string) error { return os.Remove(filepath.Join(home, configFile)) }

// Hello is what a worker says of itself.
type Hello struct {
	Name  string      `json:"name"`
	Token string      `json:"token,omitempty"`
	Info  runner.Info `json:"info"`
}

// Dial connects to the leader, if it is the one that has the key.
func (c *Config) Dial(ctx context.Context, id *identity.Identity) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dead)
	defer cancel()
	d := tls.Dialer{NetDialer: &net.Dialer{}, Config: id.Client(c.Key)}
	return d.DialContext(ctx, "tcp", c.Address)
}

type worker struct {
	config *Config
	id     *identity.Identity
	runner *runner.Local
	// home is the directory of the machine's cluster, exe borgy's file, and version its own.
	home, exe, version string
	// restart has Run return for another borgy to take its place.
	restart func()
	// retry is how long to wait before connecting again.
	retry time.Duration

	// unsettled ends the trial of a new borgy, if there is one, unless it connects before.
	unsettled *time.Timer

	mu    sync.Mutex
	state api.Worker
}

// Run works for a leader until ctx ends: its jobs go on.
// The error is ErrRestart if borgy's file, which is the runner's, is another now, or is again the one before.
func Run(ctx context.Context, home, socket string, c *Config, r *runner.Local) error {
	id, err := identity.Load(filepath.Join(home, KeyFile))
	if err != nil {
		return err
	}
	w := &worker{config: c, id: id, runner: r, home: home, exe: r.Command.Exe, version: r.Version, retry: retry}
	unsettled, err := w.began()
	if err != nil {
		return err
	}
	w.set(api.Offline, "", "it connects")
	ln, err := api.ListenUnix(socket)
	if err != nil {
		return err
	}
	parent := ctx
	ctx, stop := context.WithCancelCause(ctx)
	cancel := func() { stop(nil) }
	defer cancel()
	w.restart = func() { stop(ErrRestart) }
	if unsettled {
		w.unsettled = time.AfterFunc(settleTime, func() { stop(w.goBack("it didn't connect to the leader")) })
		defer w.unsettled.Stop()
	}
	served := make(chan error, 1)
	go func() {
		defer cancel()
		served <- api.Serve(ctx, ln, &http.Server{Handler: w.local()})
	}()
	slog.Info("working", "leader", c.Address, "key", id.Key)
	last := ""
	for ctx.Err() == nil {
		err := w.connect(ctx)
		if ctx.Err() != nil {
			break
		}
		state := api.Offline
		if _, ok := errors.AsType[pending](err); ok {
			state = api.Pending
		}
		w.set(state, "", err.Error())
		if err.Error() != last {
			slog.Warn("no leader for now", "error", err)
		}
		last = err.Error()
		select {
		case <-ctx.Done():
		case <-time.After(w.retry):
		}
	}
	err = <-served
	if cause := context.Cause(ctx); parent.Err() == nil && cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	return err
}

func (w *worker) set(state api.MachineState, name, problem string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.state = api.Worker{Leader: w.config.Address, Key: w.id.Key, Name: name, State: state, Error: problem}
}

// local answers this machine's commands: only the leader has jobs.
func (w *worker) local() http.Handler {
	internal := func(error) int { return http.StatusInternalServerError }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/worker", api.Handle(internal, func(*http.Request) (any, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.state, nil
	}))
	mux.HandleFunc("/", api.Handle(internal, func(*http.Request) (any, error) {
		return nil, api.Error{Status: http.StatusMisdirectedRequest, Message: fmt.Sprintf("this machine works for %s: run the command there, or have this one work for itself with borgy leave", w.config.Address)}
	}))
	return mux
}

// pending is that the leader doesn't take this machine yet.
type pending struct{ error }

// connect connects to the leader, and works for it until the connection ends, or ctx does.
func (w *worker) connect(ctx context.Context) error {
	info, err := w.runner.Info(ctx)
	if err != nil {
		return err
	}
	name, err := os.Hostname()
	if err != nil {
		return err
	}
	conn, err := w.config.Dial(ctx, w.id)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * dead))
	body, err := json.Marshal(Hello{Name: name, Token: w.config.Token, Info: info})
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", "https://"+w.config.Address+"/v1/connect", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", Protocol)
	if err := req.Write(conn); err != nil {
		return err
	}
	in := bufio.NewReader(conn)
	resp, err := http.ReadResponse(in, req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer resp.Body.Close()
		var e api.Error
		json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&e)
		err := fmt.Errorf("the leader answers %s: %s", resp.Status, e.Message)
		if resp.StatusCode == http.StatusAccepted {
			return pending{errors.New(e.Message)}
		}
		return err
	}
	conn.SetDeadline(time.Time{})
	if w.unsettled != nil && w.unsettled.Stop() {
		w.settled()
	}
	name = resp.Header.Get(NameHeader)
	// The jobs of a cluster have its ID.
	r := &runner.Local{Command: w.runner.Command, Docker: runner.Docker{Dirs: w.runner.Docker.Dirs, Cluster: resp.Header.Get(ClusterHeader)}, Version: w.version}
	w.set(api.Online, name, "")
	slog.Info("connected", "leader", w.config.Address, "name", name)
	ln := newOnce(&buffered{conn, in})
	err = api.Serve(ctx, ln, &http.Server{Handler: w.handler(Handler(r, r.Command.Dirs)), Protocols: Protocols(), HTTP2: received()})
	if err == nil || errors.Is(err, net.ErrClosed) {
		err = errors.New("the connection ended")
	}
	return err
}

// handler answers the leader's requests: those about jobs, and to upgrade borgy.
func (w *worker) handler(jobs http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", jobs)
	internal := func(error) int { return http.StatusInternalServerError }
	mux.HandleFunc("POST /v1/upgrade", api.Handle(internal, func(r *http.Request) (any, error) {
		var p upgradeParams
		if err := api.Body(r, &p); err != nil {
			return nil, err
		}
		if err := w.upgrade(r.Context(), p.Version); err != nil {
			slog.Error("upgrade", "to", p.Version, "error", err)
			return nil, err
		}
		// The answer goes first.
		time.AfterFunc(500*time.Millisecond, w.restart)
		return struct{}{}, nil
	}))
	return mux
}

type outputParams struct {
	Job    job.Job `json:"job"`
	Stdout int64   `json:"stdout"`
	Stderr int64   `json:"stderr"`
	Follow bool    `json:"follow"`
}

type execParams struct {
	Job  job.Job     `json:"job"`
	Exec stream.Exec `json:"exec"`
}

type dialParams struct {
	Job  job.Job `json:"job"`
	Port int     `json:"port"`
}

// Runner is what a worker runs jobs with.
type Runner interface {
	runner.Runner
	Info(context.Context) (runner.Info, error)
}

// Handler answers a leader's requests (see Client).
func Handler(r Runner, dirs runner.Dirs) http.Handler {
	status := func(err error) int {
		if errors.Is(err, runner.ErrUnavailable) {
			return http.StatusServiceUnavailable
		}
		return http.StatusInternalServerError
	}
	mux := http.NewServeMux()
	handle := func(what string, f func(context.Context, job.Job) (any, error)) {
		mux.HandleFunc("POST /v1/"+what, api.Handle(status, func(req *http.Request) (any, error) {
			var j job.Job
			if err := api.Body(req, &j); err != nil {
				return nil, err
			}
			return f(req.Context(), j)
		}))
	}
	only := func(f func(context.Context, job.Job) error) func(context.Context, job.Job) (any, error) {
		return func(ctx context.Context, j job.Job) (any, error) { return struct{}{}, f(ctx, j) }
	}
	handle("start", only(r.Start))
	handle("status", func(ctx context.Context, j job.Job) (any, error) { return r.Status(ctx, j) })
	handle("wait", only(r.Wait))
	handle("stop", only(r.Stop))
	handle("collect", only(r.Collect))
	handle("remove", only(func(ctx context.Context, j job.Job) error { return errors.Join(r.Remove(ctx, j), dirs.Clear(j)) }))
	mux.HandleFunc("POST /v1/info", api.Handle(status, func(req *http.Request) (any, error) { return r.Info(req.Context()) }))
	mux.HandleFunc("POST /v1/exec", func(w http.ResponseWriter, req *http.Request) {
		var p execParams
		api.SpliceHTTP2(w, req, status, &p, func() (stream.Conn, error) { return r.Exec(req.Context(), p.Job, p.Exec) })
	})
	mux.HandleFunc("POST /v1/dial", func(w http.ResponseWriter, req *http.Request) {
		var p dialParams
		api.SpliceHTTP2(w, req, status, &p, func() (stream.Conn, error) { return r.Dial(req.Context(), p.Job, p.Port) })
	})
	mux.HandleFunc("POST /v1/output", func(w http.ResponseWriter, req *http.Request) {
		var p outputParams
		if err := api.Body(req, &p); err != nil {
			api.Answer(w, req, status, nil, err)
			return
		}
		api.Stream(w, req, func(data func(runner.Piece) error, flush func() error) (api.Output, error) {
			out := dirs.Output(p.Job, p.Stdout, p.Stderr)
			defer out.Close()
			for {
				if err := errors.Join(out.Read(data), flush()); err != nil || !p.Follow {
					return api.Output{End: true}, err
				}
				select {
				case <-req.Context().Done():
					return api.Output{}, req.Context().Err()
				case <-time.After(50 * time.Millisecond):
				}
			}
		})
	})
	return mux
}

// buffered is a connection, some of whose bytes were read ahead.
type buffered struct {
	net.Conn
	in *bufio.Reader
}

func (b *buffered) Read(p []byte) (int, error) { return b.in.Read(p) }

// once listens for a connection that is there already, then waits for it to close.
type once struct {
	conn   chan net.Conn
	closed chan struct{}
	close  func()
	addr   net.Addr
}

func newOnce(c net.Conn) *once {
	closed := make(chan struct{})
	o := &once{make(chan net.Conn, 1), closed, sync.OnceFunc(func() { close(closed) }), c.LocalAddr()}
	o.conn <- NotifyClose(c, o.close)
	return o
}

func (o *once) Accept() (net.Conn, error) {
	select {
	case c := <-o.conn:
		return c, nil
	case <-o.closed:
		return nil, net.ErrClosed
	}
}

func (o *once) Addr() net.Addr { return o.addr }

func (o *once) Close() error {
	o.close()
	return nil
}

type notifyClose struct {
	net.Conn
	closed func()
}

// NotifyClose calls closed, once, when c is closed.
func NotifyClose(c net.Conn, closed func()) net.Conn {
	return &notifyClose{c, sync.OnceFunc(closed)}
}

func (n *notifyClose) Close() error {
	defer n.closed()
	return n.Conn.Close()
}
