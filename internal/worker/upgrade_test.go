package worker

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lachaloupe/borgy/internal/runner"
)

// A borgy that was upgraded and doesn't reach the leader, or fails each time that it starts, leaves its place to the one before.
func TestGoBack(t *testing.T) {
	defer func(d time.Duration) { settleTime = d }(settleTime)
	settleTime = 100 * time.Millisecond
	for name, c := range map[string]struct {
		state upgraded
		back  bool
	}{
		"no leader":                   {upgraded{"v1.0.0", "v2.0.0", 0}, true},
		"it failed several times":     {upgraded{"v1.0.0", "v2.0.0", maxStarts}, true},
		"another was put there since": {upgraded{"v1.0.0", "v1.5.0", 0}, false},
	} {
		dir := t.TempDir()
		exe := filepath.Join(dir, "borgy")
		for path, text := range map[string]string{exe: "new", exe + oldFile: "old"} {
			if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.state.write(dir); err != nil {
			t.Fatal(err)
		}
		dirs := runner.Dirs(filepath.Join(dir, "jobs"))
		local := &runner.Local{Command: runner.Command{Dirs: dirs, Exe: exe}, Docker: runner.Docker{Dirs: dirs}, Version: "v2.0.0"}
		ended := make(chan error, 1)
		go func() {
			ended <- Run(t.Context(), dir, filepath.Join(dir, "s"), &Config{Address: "127.0.0.1:1", Key: "k"}, local)
		}()
		var err error
		select {
		case err = <-ended:
		case <-time.After(3 * time.Second):
		}
		text, _ := os.ReadFile(exe)
		if back := errors.Is(err, ErrRestart); back != c.back || (string(text) == "old") != c.back {
			t.Errorf("%s: got %v, and %s", name, err, text)
		}
		if _, err := os.Stat(filepath.Join(dir, upgradeFile)); err == nil {
			t.Errorf("%s: it would go back again", name)
		}
	}
}
