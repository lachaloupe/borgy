package leader

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/release"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/worker"
)

const (
	// backTime is how long a machine that was upgraded has to be back: enough for it to try, and to go back to its borgy from before.
	backTime = 5 * time.Minute
	// upgradeAgain is how long to wait after a machine couldn't get its borgy.
	upgradeAgain = 10 * time.Minute
	// maxCut is how many times the connection may end during an upgrade.
	maxCut = 3
)

// upgradeTick is how often to look for a machine to upgrade.
var upgradeTick = 5 * time.Second

// upgrade is how a machine's is going.
type upgrade struct {
	// asked is whether someone did, and alone for this machine only: it then doesn't wait for one that failed.
	asked, alone bool
	// next is the version that it is getting, for now.
	next string
	// problem is why it failed, if so, and bad whether the version may be to blame: no other machine gets it then.
	problem string
	bad     bool
	// after is when to try again, and cut how many times the connection ended.
	after time.Time
	cut   int
}

// upgrader is a machine that can be upgraded from here.
type upgrader interface {
	worker.Runner
	Upgrade(ctx context.Context, version string) error
}

// keepUpgraded has the machines run this version of borgy, one at a time, for one that fails to be the only one.
func (l *Leader) keepUpgraded() {
	if l.builds.Version == release.Devel {
		return
	}
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-time.After(upgradeTick):
		}
		if m, r := l.outdated(); m != nil {
			l.upgradeMachine(m, r)
		}
	}
}

// outdated returns the next machine to upgrade, if any, and its runner.
func (l *Leader) outdated() (*machine, upgrader) {
	automatic, err := l.store.Upgrades(l.ctx)
	if err != nil {
		if l.ctx.Err() == nil {
			slog.Error("read whether to upgrade machines", "error", err)
		}
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	bad := false
	for _, m := range l.machines {
		if m.Info.Version == l.builds.Version {
			// Whoever did it.
			m.upgrade = upgrade{}
		}
		bad = bad || m.upgrade.bad
	}
	for _, m := range l.machines {
		r, ok := m.runner.(upgrader)
		if ok && m.Info.Version != l.builds.Version && (automatic || m.upgrade.asked) && !m.upgrade.bad && (!bad || m.upgrade.alone) && !time.Now().Before(m.upgrade.after) {
			m.upgrade.next, m.upgrade.problem = l.builds.Version, ""
			return m, r
		}
	}
	return nil, nil
}

// upgradeMachine upgrades a machine, and waits for it to be back.
func (l *Leader) upgradeMachine(m *machine, r upgrader) {
	log := slog.With("machine", m.Name, "to", l.builds.Version)
	log.Info("upgrade")
	err := r.Upgrade(l.ctx, l.builds.Version)
	bad, cut := true, errors.Is(err, runner.ErrUnavailable)
	if e, ok := errors.AsType[api.Error](err); ok {
		bad = e.Status != http.StatusConflict
	} else if cut {
		// Such as a laptop that sleeps, or it has it and the answer was lost: it says so once it is back.
		l.mu.Lock()
		m.upgrade.cut++
		bad = m.upgrade.cut >= maxCut
		l.mu.Unlock()
	} else if err == nil {
		err = l.back(m, r)
	}
	if l.ctx.Err() != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	m.upgrade.next = ""
	if err == nil {
		m.upgrade = upgrade{}
		log.Info("upgraded")
		return
	}
	m.upgrade.problem, m.upgrade.bad, m.upgrade.after = err.Error(), bad, time.Now().Add(upgradeAgain)
	if !cut {
		m.upgrade.cut = 0
	} else if !bad {
		m.upgrade.after = time.Time{}
	}
	log.Error("upgrade", "error", err, "others wait", bad)
}

// back waits for a machine to connect again, with this version.
func (l *Leader) back(m *machine, before upgrader) error {
	for end := time.Now().Add(backTime); time.Now().Before(end); {
		l.mu.Lock()
		removed, now, version := m.removed, m.runner, m.Info.Version
		l.mu.Unlock()
		switch {
		case removed:
			return nil
		case now == nil || now == worker.Runner(before):
		case version == l.builds.Version:
			return nil
		default:
			return fmt.Errorf("it went back to %s: borgy daemon logs there says why", version)
		}
		select {
		case <-l.ctx.Done():
			return l.ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return errors.New("it isn't back since: see borgy daemon logs there")
}

// askUpgrades has machines be upgraded, or changes whether they are by themselves.
func (l *Leader) askUpgrades(ctx context.Context, p api.Upgrade) (api.Upgrading, error) {
	if p.Automatic != nil {
		if p.Machine != "" {
			return api.Upgrading{}, api.Refuse(errors.New("automatic upgrades are for all machines"))
		}
		if err := l.store.SetUpgrades(ctx, *p.Automatic); err != nil {
			return api.Upgrading{}, err
		}
	} else if l.builds.Version == release.Devel {
		return api.Upgrading{}, api.Refuse(errors.New("the leader's borgy isn't from a release: run the line of borgy machine add on the machines instead"))
	}
	automatic, err := l.store.Upgrades(ctx)
	if err != nil {
		return api.Upgrading{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	u := api.Upgrading{Version: l.builds.Version, Automatic: automatic, Machines: []string{}}
	if p.Machine != "" && l.named(p.Machine) == nil {
		return u, noMachine(p.Machine)
	}
	for _, m := range l.machines {
		if m.Key == "" || m.Info.Version == u.Version || p.Machine != "" && p.Machine != m.Name {
			continue
		}
		if u.Machines = append(u.Machines, m.Name); p.Automatic == nil && m.upgrade.next == "" {
			m.upgrade = upgrade{asked: true, alone: p.Machine != ""}
		}
	}
	return u, nil
}
