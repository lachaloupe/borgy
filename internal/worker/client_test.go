package worker

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
)

// Output that is gone on the machine before the leader copied it is a gap there, and the rest is the same.
func TestCollectTrimmed(t *testing.T) {
	there, here := runner.Dirs(t.TempDir()), runner.Dirs(t.TempDir())
	s := httptest.NewServer(Handler(&runner.Local{Command: runner.Command{Dirs: there}}, there))
	defer s.Close()
	c := NewClient(&http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", s.Listener.Addr().String())
	}}, here)
	j := job.Job{ID: "a", Service: "web", Spec: job.Spec{Command: []string{"x"}}}
	files, err := there.Append(j)
	if err != nil {
		t.Fatal(err)
	}
	line := []byte(strings.Repeat("x", 1023) + "\n")
	files[0].Write(line)
	if err := c.Collect(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		files[0].Write(bytes.Repeat(line, 1024))
	}
	files[1].Write([]byte("err\n"))
	if err := c.Collect(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr []byte
	var gone int64
	out := here.Output(j, 0, 0)
	defer out.Close()
	if err := out.Read(func(p runner.Piece) error {
		stdout, stderr = append(stdout, p.Stdout...), append(stderr, p.Stderr...)
		gone += p.StdoutGone
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if total := int64(50<<20 + 1024); gone == 0 || gone+int64(len(stdout)) != total || len(bytes.ReplaceAll(stdout, line, nil)) != 0 || string(stderr) != "err\n" {
		t.Errorf("%d bytes are gone, %d are left, stderr %q", gone, len(stdout), stderr)
	}
}
