package leader

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/identity"
	"github.com/lachaloupe/borgy/internal/release"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/store"
	"github.com/lachaloupe/borgy/internal/worker"
)

// upgradable is a machine that says how its upgrade went.
type upgradable struct {
	*fake
	up func(version string) error
}

func (u *upgradable) Upgrade(_ context.Context, version string) error { return u.up(version) }

func TestUpgrades(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		l.builds = release.New(t.TempDir(), "v2.0.0", "")
		l.machines[0].Info.Version = "v2.0.0"
		busy, order := 0, ""
		// comes has a machine be back with a version, a while after its upgrade.
		comes := func(name string, after time.Duration, version string) func(string) error {
			return func(to string) error {
				if busy++; busy > 1 {
					t.Error("two at once")
				}
				order += name + " "
				go func() {
					time.Sleep(time.Second)
					m := l.named(name)
					cut(l, m, nil)
					time.Sleep(after)
					l.mu.Lock()
					defer l.mu.Unlock()
					busy--
					if version == "" {
						return
					}
					m.Info.Version = version
					m.runner = &upgradable{newFake(), func(string) error { return errors.New("again") }}
				}()
				return nil
			}
		}
		add := func(name, version string, up func(string) error) *machine {
			info := newFake().info
			info.Version = version
			m := join(t, l, name, nil, info)
			l.mu.Lock()
			m.runner = &upgradable{newFake(), up}
			l.mu.Unlock()
			return m
		}
		state := func() string {
			var all []string
			for _, m := range l.listMachines()[1:] {
				all = append(all, strings.TrimSpace(fmt.Sprintf("%s %s %s", m.Name, m.Version, m.Problem)))
			}
			return strings.Join(all, ", ")
		}
		says := func(want string) {
			t.Helper()
			if got := state(); got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
		}
		add("a", "v1.0.0", comes("a", time.Second, "v2.0.0"))
		tries := 0
		add("full", "v1.0.0", func(string) error {
			if tries++; tries > 1 {
				return comes("full", time.Second, "v2.0.0")("")
			}
			return api.Error{Status: http.StatusConflict, Message: "no space"}
		})
		back := add("back", "v1.0.0", comes("back", 3*time.Minute, "v1.0.0"))
		add("last", "v1.0.0", comes("last", time.Second, "v2.0.0"))
		if err := s.SetUpgrades(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		l.jobs.Go(l.keepUpgraded)
		time.Sleep(time.Minute)
		says("a v1.0.0, full v1.0.0, back v1.0.0, last v1.0.0")
		if _, err := l.askUpgrades(t.Context(), api.Upgrade{Machine: "none"}); err == nil {
			t.Error("upgraded no machine")
		}
		if u, err := l.askUpgrades(t.Context(), api.Upgrade{Machine: "a"}); err != nil || len(u.Machines) != 1 || u.Automatic {
			t.Errorf("got %+v, %v", u, err)
		}
		time.Sleep(time.Minute)
		says("a v2.0.0, full v1.0.0, back v1.0.0, last v1.0.0")

		// One that can't get it lets the others go on, but one that fails with it doesn't.
		on := true
		if u, err := l.askUpgrades(t.Context(), api.Upgrade{Automatic: &on}); err != nil || !u.Automatic || len(u.Machines) != 3 {
			t.Errorf("got %+v, %v", u, err)
		}
		time.Sleep(5 * time.Minute)
		says("a v2.0.0, full v1.0.0 no space, back v1.0.0 it went back to v1.0.0: borgy daemon logs there says why, last v1.0.0")
		time.Sleep(time.Hour)
		if order != "a back " {
			t.Errorf("got %s", order)
		}
		// Until someone tries again.
		l.mu.Lock()
		back.runner = &upgradable{newFake(), comes("back", 2*time.Second, "v2.0.0")}
		l.mu.Unlock()
		if _, err := l.askUpgrades(t.Context(), api.Upgrade{Machine: "back"}); err != nil {
			t.Error(err)
		}
		time.Sleep(20 * time.Minute)
		says("a v2.0.0, full v2.0.0, back v2.0.0, last v2.0.0")

		// One that isn't back holds the others, until it is.
		gone := add("gone", "v1.0.0", comes("gone", time.Second, ""))
		var cuts atomic.Int32
		add("cut", "v1.0.0", func(string) error {
			switch cuts.Add(1) {
			case 1:
				return fmt.Errorf("%w: cut", runner.ErrUnavailable)
			case 2:
				return api.Error{Status: http.StatusConflict, Message: "no space"}
			}
			return comes("cut", time.Second, "v2.0.0")("")
		})
		add("after", "v1.0.0", comes("after", time.Second, "v2.0.0"))
		add("named", "v1.0.0", comes("named", time.Second, "v2.0.0"))
		time.Sleep(10 * time.Minute)
		if got := state(); !strings.Contains(got, "gone v1.0.0 it isn't back") || !strings.HasSuffix(got, "cut v1.0.0, after v1.0.0, named v1.0.0") {
			t.Errorf("got %s", got)
		}
		// But not one that someone names.
		if _, err := l.askUpgrades(t.Context(), api.Upgrade{Machine: "named"}); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Minute)
		if got := state(); !strings.HasSuffix(got, "cut v1.0.0, after v1.0.0, named v2.0.0") {
			t.Errorf("got %s", got)
		}
		l.mu.Lock()
		gone.Info.Version = "v2.0.0"
		l.mu.Unlock()
		// One whose connection ended, and that then can't get it, waits as long as others do, and they go on.
		time.Sleep(time.Minute)
		if got := state(); !strings.HasSuffix(got, "gone v2.0.0, cut v1.0.0 no space, after v2.0.0, named v2.0.0") || cuts.Load() != 2 {
			t.Errorf("got %s, after %d tries", got, cuts.Load())
		}
		time.Sleep(20 * time.Minute)
		if got := state(); !strings.HasSuffix(got, "cut v2.0.0, after v2.0.0, named v2.0.0") {
			t.Errorf("got %s", got)
		}
	})
}

// A worker takes the leader's borgy, and says so once it is that one.
func TestUpgradeWorker(t *testing.T) {
	defer func(d time.Duration) { upgradeTick = d }(upgradeTick)
	upgradeTick = 50 * time.Millisecond
	l, end := lead(t, open(t), newFake())
	defer end()
	script := func(path, version string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho "+version+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l.exe = filepath.Join(l.home, "borgy")
	script(l.exe, "v3.0.0")
	l.builds = release.New(t.TempDir(), "v2.0.0", "")
	invited, err := l.invite(t.Context(), api.Invite{Address: "127.0.0.1", Port: freePort(t), Name: "pi"}, false)
	if err != nil {
		t.Fatal(err)
	}
	parts := regexp.MustCompile(`https://(.*)/install \| sh -s (\w+)$`).FindStringSubmatch(invited.Command)
	home := t.TempDir()
	if _, err := identity.Load(filepath.Join(home, worker.KeyFile)); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(home, "borgy")
	script(exe, "v1.0.0")
	work := func(version string) (ended chan error, stop func()) {
		ctx, cancel := context.WithCancel(t.Context())
		ended = make(chan error, 1)
		dirs := runner.Dirs(filepath.Join(home, "jobs"))
		local := &runner.Local{Command: runner.Command{Dirs: dirs, Exe: exe}, Docker: runner.Docker{Dirs: dirs}, Version: version}
		go func() {
			ended <- worker.Run(ctx, home, filepath.Join(home, "s"), &worker.Config{Address: parts[1], Key: l.door.id.Key, Token: parts[2]}, local)
		}()
		return ended, cancel
	}
	pi := func() api.Machine {
		for _, m := range l.listMachines() {
			if m.Name == "pi" {
				return m
			}
		}
		return api.Machine{}
	}
	l.jobs.Go(l.keepUpgraded)
	ended, stop := work("v1.0.0")
	defer stop()
	eventually(t, "refuses another version", func() bool { return strings.Contains(pi().Problem, `says that it is "v3.0.0", and not v2.0.0`) })
	if left, _ := filepath.Glob(filepath.Join(home, ".borgy.*")); len(left) > 0 {
		t.Errorf("it left %s", left)
	}
	script(l.exe, "v2.0.0")
	if _, err := l.askUpgrades(t.Context(), api.Upgrade{}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if !errors.Is(err, worker.ErrRestart) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it isn't upgraded")
	}
	if text, _ := os.ReadFile(exe); !strings.Contains(string(text), "v2.0.0") {
		t.Errorf("got %s", text)
	}
	if text, _ := os.ReadFile(exe + ".old"); !strings.Contains(string(text), "v1.0.0") {
		t.Errorf("the one before: got %s", text)
	}
	ended, stop = work("v2.0.0")
	eventually(t, "upgraded", func() bool {
		m := pi()
		return m.State == api.Online && m.Version == "v2.0.0" && m.Next == "" && m.Problem == ""
	})
	// It says the same when the leader asks.
	if l.refresh(t.Context()); pi().Version != "v2.0.0" {
		t.Errorf("got %+v", pi())
	}
	if _, err := os.Stat(exe + ".old"); err == nil {
		t.Error("the one before is still there")
	}
	stop()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}
