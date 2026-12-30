package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/identity"
)

const (
	// upgradeFile says that borgy was upgraded, until the new one connects to the leader.
	upgradeFile = "upgrade.json"
	// oldFile is added to the name of borgy's file, for the one before.
	oldFile = ".old"
	// maxStarts is how many times a new borgy may start without connecting, as one that fails is started again.
	maxStarts = 3
	// downloadTime is how long the leader has to give a borgy, which it may have to download first.
	downloadTime = 10 * time.Minute
)

// settleTime is how long a new borgy has to connect to the leader.
var settleTime = 2 * time.Minute

// ErrRestart is that borgy's file is another now: the process is to run that one.
var ErrRestart = errors.New("borgy is to restart")

// upgraded is what is in upgradeFile.
type upgraded struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Starts int    `json:"starts"`
}

type upgradeParams struct {
	Version string `json:"version"`
}

// Upgrade has the machine run the leader's version of borgy: it answers once it has it, then restarts.
// The error is an api.Error of status 409 if it can't get it, which says nothing of whether it works.
func (c *Client) Upgrade(ctx context.Context, version string) error {
	return c.call(ctx, "upgrade", upgradeParams{version}, nil)
}

// upgrade puts the leader's borgy in the place of this one.
func (w *worker) upgrade(ctx context.Context, version string) error {
	ctx, cancel := context.WithTimeout(ctx, downloadTime)
	defer cancel()
	refuse := func(err error) error { return api.Error{Status: http.StatusConflict, Message: err.Error()} }
	f, err := os.CreateTemp(filepath.Dir(w.exe), ".borgy.*")
	if err != nil {
		return refuse(err)
	}
	defer os.Remove(f.Name())
	err = errors.Join(w.config.download(ctx, w.id, f), f.Chmod(0o755), f.Sync(), f.Close())
	if err != nil {
		return refuse(err)
	}
	if err := says(ctx, f.Name(), version); err != nil {
		return err
	}
	// There is a borgy there at all times.
	old := w.exe + oldFile
	if err := os.Remove(old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return refuse(err)
	}
	if err := os.Link(w.exe, old); err != nil {
		return refuse(err)
	}
	if err := (upgraded{From: w.version, To: version}).write(w.home); err != nil {
		return refuse(err)
	}
	if err := os.Rename(f.Name(), w.exe); err != nil {
		return refuse(errors.Join(err, os.Remove(filepath.Join(w.home, upgradeFile))))
	}
	slog.Info("upgraded", "from", w.version, "to", version)
	return nil
}

// download gets the leader's borgy for this system.
func (c *Config) download(ctx context.Context, id *identity.Identity, to io.Writer) error {
	client := http.Client{Transport: &http.Transport{
		DialTLSContext:    func(ctx context.Context, _, _ string) (net.Conn, error) { return c.Dial(ctx, id) },
		DisableKeepAlives: true,
	}}
	req, err := http.NewRequestWithContext(ctx, "GET", "https://"+c.Address+"/borgy/"+runtime.GOOS+"-"+runtime.GOARCH, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 1000))
		return errors.New(strings.TrimSpace(string(text)))
	}
	_, err = io.Copy(to, resp.Body)
	return err
}

// says checks that a borgy runs here, and is of a version.
func says(ctx context.Context, exe, version string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, exe, "version").Output()
	if err != nil {
		return fmt.Errorf("the new borgy doesn't run: %w", err)
	}
	if got := strings.TrimSpace(string(out)); got != version {
		return fmt.Errorf("the new borgy says that it is %.40q, and not %s", got, version)
	}
	return nil
}

func (u upgraded) write(home string) error {
	data, err := json.Marshal(u)
	if err != nil {
		return err
	}
	path := filepath.Join(home, upgradeFile)
	if err := os.WriteFile(path+".tmp", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// began notes that borgy starts, and says if it was just upgraded.
// The error is ErrRestart if it already started several times since, and never connected.
func (w *worker) began() (unsettled bool, err error) {
	path := filepath.Join(w.home, upgradeFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	var u upgraded
	if err := json.Unmarshal(data, &u); err != nil || u.To != w.version {
		// Someone put another there since.
		return false, os.Remove(path)
	}
	if u.Starts++; u.Starts > maxStarts {
		return false, w.goBack("it failed each time that it started")
	}
	return true, u.write(w.home)
}

// goBack has the borgy from before the upgrade take its place again.
func (w *worker) goBack(why string) error {
	slog.Error("go back to the borgy before the upgrade", "version", w.version, "reason", why)
	if err := os.Rename(w.exe+oldFile, w.exe); err != nil {
		return err
	}
	return errors.Join(ErrRestart, os.Remove(filepath.Join(w.home, upgradeFile)))
}

// settled notes that the borgy after an upgrade works.
func (w *worker) settled() {
	for _, path := range []string{filepath.Join(w.home, upgradeFile), w.exe + oldFile} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("after an upgrade", "error", err)
		}
	}
}
