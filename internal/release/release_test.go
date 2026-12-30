package release

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// site serves a release v1.2.3, whose files are their own names, except those in bad.
func site(t *testing.T, bad ...string) (url string, requests *atomic.Int32) {
	requests = new(atomic.Int32)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		file, ok := strings.CutPrefix(r.URL.Path, "/v1.2.3/")
		switch {
		case !ok:
			http.NotFound(w, r)
		case file == sums:
			for _, p := range Platforms {
				fmt.Fprintf(w, "%x  %s\n", sha256.Sum256([]byte(File(p))), File(p))
			}
		default:
			for _, b := range bad {
				if file == File(b) {
					file = "cut sh"
				}
			}
			io.WriteString(w, file)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL, requests
}

func read(t *testing.T, b *Builds, platform string) string {
	t.Helper()
	f, err := b.Open(t.Context(), platform)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestFetch(t *testing.T) {
	url, requests := site(t)
	dir := t.TempDir()
	for _, d := range []string{"v1.2.2", "mine"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	b := New(dir, "v1.2.3", url+"/")
	if got := read(t, b, "linux-arm64"); got != "borgy-linux-arm64" {
		t.Errorf("got %q", got)
	}
	if err := b.Fetch(t.Context(), "linux-amd64"); err != nil {
		t.Fatal(err)
	}
	// Only the builds of this version stay, and nothing that isn't borgy's goes.
	entries, _ := filepath.Glob(filepath.Join(dir, "*"))
	files, _ := os.ReadDir(filepath.Join(dir, "v1.2.3"))
	if len(entries) != 2 || len(files) != 1 {
		t.Errorf("got %v and %v", entries, files)
	}
	// They are there from then on.
	before := requests.Load()
	if err := New(dir, "v1.2.3", url).Fetch(t.Context(), "linux-amd64"); err != nil || requests.Load() != before {
		t.Errorf("got %v after %d requests, and %d before", err, requests.Load(), before)
	}
}

func TestRefuse(t *testing.T) {
	url, requests := site(t, "linux-arm64")
	dir := t.TempDir()
	b := New(dir, "v1.2.3", url)
	if err := os.Mkdir(filepath.Join(dir, "v1.2.2"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := b.Fetch(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "isn't what") {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "v1.2.2")); err != nil {
		t.Error("removed the last version without all of the next:", err)
	}
	before := requests.Load()
	if _, err := b.Open(t.Context(), "linux-arm64"); !errors.Is(err, ErrNone) || requests.Load() != before {
		t.Errorf("got %v after %d requests, and %d before", err, requests.Load(), before)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "v1.2.3", "*arm64")); len(files) != 0 {
		t.Errorf("got %v", files)
	}
	for _, c := range []struct{ version, platform string }{{"v1.2.3", "../v1.2.2"}, {"v1.2.3", "linux-386"}, {"v1.2.3", "darwin-arm64"}, {"v9.9.9", "linux-amd64"}, {"", "linux-amd64"}} {
		if _, err := New(dir, c.version, url).Open(t.Context(), c.platform); !errors.Is(err, ErrNone) {
			t.Errorf("%v: got %v", c, err)
		}
	}
}

// Without a release, or the internet, someone puts them there.
func TestCopied(t *testing.T) {
	dir := t.TempDir()
	b := New(dir, "../..", "http://127.0.0.1:1")
	if err := b.Fetch(t.Context(), ""); err != nil {
		t.Error(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, Devel), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, Devel, "borgy-linux-arm64"), []byte("copied"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := read(t, b, "linux-arm64"); got != "copied" {
		t.Errorf("got %q", got)
	}
}
