package leader

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
)

func TestRequests(t *testing.T) {
	l, end := lead(t, open(t), newFake())
	defer end()
	h := l.handler()
	for _, c := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{"POST", "/v1/jobs", `{"image":"a","cpu":1000}`, 200, `"state":"starting"`},
		{"POST", "/v1/jobs", `{"cpu":1000}`, 400, "needs a command"},
		{"POST", "/v1/jobs", `{"command":["a"],"cpu":99000}`, 400, "could ever run it"},
		// A rule on the body before borgy would have read another image.
		{"POST", "/v1/jobs", `{"image":"a","Image":"b","cpu":1000}`, 400, "Image"},
		{"POST", "/v1/jobs", `{"image":"a","image":"b","cpu":1000}`, 400, "duplicate"},
		{"POST", "/v1/jobs", `{"image":"a","cpu":1000}{"image":"b"}`, 400, "error"},
		{"POST", "/v1/jobs", `{"image":"a","tpu":1}`, 400, "tpu"},
		{"POST", "/v1/jobs", ``, 400, "error"},
		{"GET", "/v1/jobs", "", 200, `[{"id"`},
		{"GET", "/v1/jobs?all=maybe", "", 400, "maybe"},
		{"GET", "/v1/jobs?all=true&all=false", "", 400, "all"},
		{"POST", "/v1/jobs/none/stop", "", 404, "no such job"},
		{"GET", "/v1/jobs/none/logs", "", 404, "no such job"},
		{"GET", "/v1/jobs/none/logs?stdout=-1", "", 400, "stdout"},
		{"POST", "/v1/services", `{"name":"a","job":{"image":"a","cpu":1000}}`, 200, `"service":{"account":"local"`},
		{"POST", "/v1/services", `{"name":"a","image":"a","cpu":1000}`, 400, "image"},
		{"GET", "/v1/services", "", 200, `[{"service"`},
		{"GET", "/v1/services/a", "", 200, `"name":"a"`},
		{"POST", "/v1/services/a/stop", "", 200, `"state":"stopped"`},
		{"POST", "/v1/services/a/restart", "", 400, "start it"},
		{"POST", "/v1/services/a/remove", "", 200, `"name":"a"`},
		{"POST", "/v1/services/a/start", "", 404, "no service a"},
		{"POST", "/v1/volumes/a/add", `{"dir":"/a"}`, 200, `"dir":"/a"`},
		{"GET", "/v1/volumes", "", 200, `[{"name":"a"`},
		{"POST", "/v1/volumes/a/remove", `{}`, 200, `"dir":"/a"`},
		{"POST", "/v1/volumes/a/remove", `{}`, 404, "no volume a"},
		{"GET", "/v2/jobs", "", 501, "another version"},
		{"DELETE", "/v1/jobs", "", 501, "another version"},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, strings.NewReader(c.body)))
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s %s %s: got %d %s", c.method, c.path, c.body, w.Code, w.Body)
		}
	}
}

// A leader that ends doesn't answer that it can't, and leaves no request behind.
func TestLeaderEnds(t *testing.T) {
	f := newFake()
	l, end := lead(t, open(t), f)
	defer end()
	l.dirs = "/nonexistent"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// A socket's path can't be long.
	dir, err := os.MkdirTemp("", "")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s")
	ended := make(chan error, 1)
	go func() {
		ln, err := api.ListenUnix(socket)
		if err == nil {
			err = api.Serve(ctx, ln, &http.Server{Handler: l.handler()})
		}
		ended <- err
	}()

	c := api.NewClient(func(context.Context) (net.Conn, error) {
		for {
			if c, err := net.Dial("unix", socket); err == nil || t.Context().Err() != nil {
				return c, err
			}
			time.Sleep(time.Millisecond)
		}
	})
	j, err := c.Submit(t.Context(), job.Spec{Image: "a", CPU: 1000})
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, cancel)
	_, err = c.Logs(t.Context(), j.ID, api.Logs{Follow: true}, nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("got %v", err)
	}
	if err := <-ended; err != nil {
		t.Error("listen:", err)
	}
}
