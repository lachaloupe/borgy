// Package release has the borgy of other systems, for the machines that join: a leader keeps those of its own version, from its release.
package release

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// URL is where releases are, each at its tag.
	URL = "https://github.com/lachaloupe/borgy/releases/download"
	// Devel is the version of a borgy that isn't from a release.
	Devel = "devel"
	// sums has the digests of a release's files.
	sums = "SHA256SUMS"
	// retry is how long a download that failed isn't tried again: anyone on the network may ask for it.
	retry = 10 * time.Second
)

// Platforms are the systems that a release is for, as ci/dist.sh makes them, and unreleased those that someone has to build borgy for.
var (
	Platforms  = []string{"linux-arm64", "linux-amd64"}
	unreleased = []string{"darwin-arm64", "darwin-amd64"}
)

var tag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

// ErrNone says that there is no borgy for a system.
var ErrNone = errors.New("no borgy")

// Builds are the files of one release, in a directory.
type Builds struct {
	// Version is the release's tag, or Devel.
	Version string
	dir     string // of all versions
	url     string
	client  http.Client

	mu     sync.Mutex // held during a download
	failed map[string]failure
}

type failure struct {
	at  time.Time
	err error
}

// Version is a borgy's version, as cli has it: that of its release, or Devel.
func Version(v string) string {
	if !tag.MatchString(v) {
		return Devel
	}
	return v
}

// New returns the builds of a version, that are kept in dir, and come from url if they aren't there.
func New(dir, version, url string) *Builds {
	return &Builds{Version: Version(version), dir: dir, url: strings.TrimRight(url, "/"), client: http.Client{Timeout: 15 * time.Minute}, failed: map[string]failure{}}
}

// File is the name of the build for a platform.
func File(platform string) string { return "borgy-" + platform }

func (b *Builds) path(platform string) string { return filepath.Join(b.dir, b.Version, File(platform)) }

// Open opens the build for a platform, which it downloads if it isn't there. The error is ErrNone if it can't be had.
func (b *Builds) Open(ctx context.Context, platform string) (*os.File, error) {
	if !slices.Contains(Platforms, platform) && !slices.Contains(unreleased, platform) {
		return nil, fmt.Errorf("%w for %s", ErrNone, platform)
	}
	f, err := os.Open(b.path(platform))
	if !errors.Is(err, fs.ErrNotExist) {
		return f, err
	}
	if err := b.fetch(ctx, platform); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNone, err)
	}
	return os.Open(b.path(platform))
}

// Fetch downloads the builds that aren't there, except the one for own, then removes those of other versions.
func (b *Builds) Fetch(ctx context.Context, own string) error {
	if b.Version == Devel {
		return nil
	}
	var errs []error
	for _, p := range Platforms {
		if p != own {
			errs = append(errs, b.fetch(ctx, p))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return b.prune()
}

func (b *Builds) prune() error {
	entries, err := os.ReadDir(b.dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() && e.Name() != b.Version && tag.MatchString(e.Name()) {
			errs = append(errs, os.RemoveAll(filepath.Join(b.dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// fetch downloads a build, unless it is there.
func (b *Builds) fetch(ctx context.Context, platform string) error {
	if b.Version == Devel {
		return errors.New("this borgy isn't from a release")
	}
	if !slices.Contains(Platforms, platform) {
		return fmt.Errorf("releases have none for %s", platform)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := os.Stat(b.path(platform)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if f, ok := b.failed[platform]; ok && time.Since(f.at) < retry {
		return f.err
	}
	err := b.download(ctx, platform)
	if err != nil {
		b.failed[platform] = failure{time.Now(), err}
		slog.Warn("download borgy for other machines", "version", b.Version, "platform", platform, "error", err)
		return err
	}
	slog.Info("downloaded borgy for other machines", "version", b.Version, "platform", platform)
	return nil
}

func (b *Builds) get(ctx context.Context, file string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", b.url+"/"+b.Version+"/"+file, nil)
	if err != nil {
		return nil, err
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %s", req.URL.Redacted(), resp.Status)
	}
	return resp.Body, nil
}

// digest returns what the release says that a file's digest is.
func (b *Builds) digest(ctx context.Context, file string) (string, error) {
	body, err := b.get(ctx, sums)
	if err != nil {
		return "", err
	}
	defer body.Close()
	lines := bufio.NewScanner(io.LimitReader(body, 64<<10))
	for lines.Scan() {
		if f := strings.Fields(lines.Text()); len(f) == 2 && f[1] == file {
			return f[0], nil
		}
	}
	if err := lines.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("%s of %s has no %s", sums, b.Version, file)
}

func (b *Builds) download(ctx context.Context, platform string) error {
	want, err := b.digest(ctx, File(platform))
	if err != nil {
		return err
	}
	body, err := b.get(ctx, File(platform))
	if err != nil {
		return err
	}
	defer body.Close()
	dir := filepath.Dir(b.path(platform))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".download-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, sum), body); err != nil {
		return err
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != want {
		return fmt.Errorf("%s of %s isn't what %s says: its digest is %s, and not %s", File(platform), b.Version, sums, got, want)
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), b.path(platform))
}
