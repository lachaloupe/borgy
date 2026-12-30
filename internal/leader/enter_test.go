package leader

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/stream"
	"github.com/lachaloupe/borgy/internal/worker"
)

// Commands in jobs, and their ports, here and on another machine.
func TestEnter(t *testing.T) {
	f, far := newFake(), newFake()
	l, end := lead(t, open(t), f)
	defer end()
	m := join(t, l, "far", nil, far.info)
	// The other machine is behind HTTP/2, as a worker is.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: worker.Handler(far, runner.Dirs(t.TempDir())), Protocols: worker.Protocols(), HTTP2: worker.HTTP2}
	go s.Serve(ln)
	defer s.Close()
	l.mu.Lock()
	m.runner = worker.NewClient(&http.Transport{Protocols: worker.Protocols(), DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", ln.Addr().String())
	}}, runner.Dirs(t.TempDir()))
	l.mu.Unlock()

	socket := filepath.Join(t.TempDir(), "s")
	unix, err := api.ListenUnix(socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- api.Serve(ctx, unix, &http.Server{Handler: l.handler()}) }()
	c := api.NewClient(func(context.Context) (net.Conn, error) { return net.Dial("unix", socket) })

	says := func(conn stream.Conn, err error, want string) {
		t.Helper()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(conn, "hello")
		conn.CloseWrite()
		if got, err := io.ReadAll(conn); string(got) != want || err != nil {
			t.Errorf("got %q, %v, want %q", got, err, want)
		}
	}
	refuses := func(status int, err error) {
		t.Helper()
		if e, ok := errors.AsType[api.Error](err); !ok || e.Status != status {
			t.Errorf("got %v, want %d", err, status)
		}
	}
	var last string
	for _, machine := range []string{l.name(), "far"} {
		j, err := l.submit(t.Context(), job.Spec{Command: []string{"x"}, CPU: 1000, Machine: machine})
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, "running", func() bool {
			j, _, err := l.find(t.Context(), j.ID)
			return err == nil && j.State == job.Running
		})
		conn, err := c.Exec(t.Context(), j.ID, stream.Exec{Command: []string{"a", "b"}})
		says(conn, err, "a b:hello")
		conn, err = c.Connect(t.Context(), j.ID, 80)
		says(conn, err, "80:hello")
		last = j.ID
	}
	_, err = c.Connect(t.Context(), last, 0)
	refuses(http.StatusBadRequest, err)
	_, err = c.Exec(t.Context(), "nonsense", stream.Exec{})
	refuses(http.StatusNotFound, err)
	refuses(http.StatusUpgradeRequired, c.Call(t.Context(), "POST", "/v1/jobs/"+last+"/exec", stream.Exec{}, nil))
	far.fail(errors.New("no port"))
	_, err = c.Connect(t.Context(), last, 80)
	refuses(http.StatusInternalServerError, err)
	far.fail(nil)

	// The leader's end ends them.
	conn, err := c.Exec(t.Context(), last, stream.Exec{Command: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	io.ReadAll(conn)
	if err := <-served; err != nil {
		t.Error(err)
	}

	l.mu.Lock()
	m.runner = nil
	l.mu.Unlock()
	if _, err := l.runnerOf(m).Dial(t.Context(), job.Job{}, 1); !errors.Is(err, runner.ErrUnavailable) {
		t.Errorf("offline: got %v", err)
	}
	if _, err := (gone{}).Exec(t.Context(), job.Job{}, stream.Exec{}); !errors.Is(err, runner.ErrUnavailable) {
		t.Errorf("gone: got %v", err)
	}
}
