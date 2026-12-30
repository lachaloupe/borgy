package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lachaloupe/borgy/internal/job"
)

func client(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return NewClient(func(ctx context.Context) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", s.Listener.Addr().String())
	})
}

func logs(t *testing.T, answer string) (string, error) {
	t.Helper()
	c := client(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, answer) })
	got := ""
	_, err := c.Logs(t.Context(), "a", Logs{}, func(o Output) error {
		got += string(o.Stdout)
		return nil
	})
	return got, err
}

// What the other side answers isn't a connection that fails: only then may a client ask another.
func TestLogsEnd(t *testing.T) {
	out := `{"stdout":"aGk="}` + "\n"
	if got, err := logs(t, out+`{"job":{"id":"a"}}`); got != "hi" || err != nil {
		t.Errorf("got %q, %v", got, err)
	}
	got, err := logs(t, out+`{"error":"no more"}`)
	if e, ok := errors.AsType[Error](err); got != "hi" || !ok || e.Message != "no more" {
		t.Errorf("got %q, %v", got, err)
	}
	if got, err := logs(t, out); got != "hi" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestErrors(t *testing.T) {
	for answer, want := range map[string]string{`{"error":"why"}`: "why", "denied\n": "403 Forbidden: denied", "": "403 Forbidden:"} {
		c := client(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, answer)
		})
		_, err := c.Submit(t.Context(), job.Spec{})
		if e, ok := errors.AsType[Error](err); !ok || e.Status != http.StatusForbidden || e.Message != want {
			t.Errorf("%q: got %v", answer, err)
		}
	}
	failure := errors.New("failure")
	c := NewClient(func(context.Context) (net.Conn, error) { return nil, failure })
	if _, err := c.List(t.Context(), false, nil); err != failure {
		t.Errorf("got %v", err)
	}
	for _, id := range []string{"", "..", "a/b", "a?b"} {
		if _, err := c.Stop(t.Context(), id); err == failure || err == nil {
			t.Errorf("%q: got %v", id, err)
		}
	}
}

func TestInterrupted(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"stdout":"aGk="}`)
		http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(t.Context())
	_, err := c.Logs(ctx, "a", Logs{Follow: true}, func(Output) error {
		cancel()
		return nil
	})
	if err != context.Canceled {
		t.Errorf("got %v", err)
	}
}
