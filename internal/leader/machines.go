package leader

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/identity"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/release"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/store"
	"github.com/lachaloupe/borgy/internal/stream"
	"github.com/lachaloupe/borgy/internal/worker"
)

const (
	defaultPort = 2017
	// inviteTime is how long an invitation may be used.
	inviteTime = time.Hour
	// pendingTime is how long to show a machine that asked to join, and pendingMax how many at once: anyone may ask.
	pendingTime = time.Minute
	pendingMax  = 100
	// buildsDir has the borgy of other systems than the leader's, by version.
	buildsDir = "dist"
)

// machine is a machine that runs jobs. All but its name and key are under Leader.mu.
type machine struct {
	store.Machine
	// runner runs its jobs, or is nil while it is offline.
	runner  worker.Runner
	address string
	// disconnect ends its connection.
	disconnect       func()
	freeCPU, freeMem int64
	// busy are the GPUs that jobs have, by ID.
	busy map[string]bool
	// since is when it went offline, or when the leader started, if it is.
	since time.Time
	// removed has its jobs be lost.
	removed bool
	upgrade upgrade
}

// offline and gone stand for the runner of a machine that isn't there: as long as there is no status, nothing else is asked.
type (
	offline struct{ runner.Runner }
	gone    struct{ runner.Runner }
)

var errOffline = fmt.Errorf("the machine is %w", runner.ErrUnavailable)

func (offline) Status(context.Context, job.Job) (runner.Status, error) {
	return runner.Status{}, errOffline
}

func (offline) Remove(context.Context, job.Job) error { return errOffline }

func (offline) Exec(context.Context, job.Job, stream.Exec) (stream.Conn, error) {
	return nil, errOffline
}
func (offline) Dial(context.Context, job.Job, int) (stream.Conn, error) { return nil, errOffline }

func (gone) Exec(context.Context, job.Job, stream.Exec) (stream.Conn, error) { return nil, errOffline }
func (gone) Dial(context.Context, job.Job, int) (stream.Conn, error)         { return nil, errOffline }

func (gone) Status(context.Context, job.Job) (runner.Status, error) {
	return runner.Status{Phase: runner.Lost, Error: "its machine was removed"}, nil
}
func (gone) Remove(context.Context, job.Job) error { return nil }

// runnerOf returns what to ask about a machine's jobs now.
func (l *Leader) runnerOf(m *machine) runner.Runner {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case m.removed:
		return gone{}
	case m.runner == nil:
		return offline{}
	}
	return m.runner
}

// refuses says why the machine could never run a job, or nothing if it could.
func (m *machine) refuses(s *job.Spec) string {
	has := func(c string) bool {
		return slices.Contains(m.Info.Capabilities, c) || slices.Contains(m.Capabilities, c)
	}
	if s.GPU > len(m.Info.GPUs) {
		return cmp.Or(m.Info.Lacks["gpu"], fmt.Sprintf("it needs %d GPUs, and this one has %d", s.GPU, len(m.Info.GPUs)))
	}
	for _, v := range s.Volumes {
		if _, ok := m.Volumes[v.Name]; v.Name != "" && !ok {
			return "it needs the volume " + v.Name
		}
	}
	needs := s.Needs
	if s.Image != "" {
		needs = append([]string{"docker"}, needs...)
	}
	switch {
	case m.Paused:
		return "it takes no jobs until borgy machine resume " + m.Name
	case m.Info.Protocol < runner.Protocol:
		return "its borgy is too old for this one: upgrade it"
	case s.CPU > m.Info.CPU:
		return fmt.Sprintf("it needs %s CPUs, and this one has %s", cpus(s.CPU), cpus(m.Info.CPU))
	case s.Mem > m.Info.Mem:
		return fmt.Sprintf("it needs %d MiB of memory, and this one has %d", s.Mem>>20, m.Info.Mem>>20)
	}
	for _, need := range needs {
		if !has(need) {
			return cmp.Or(m.Info.Lacks[need], "it needs "+need)
		}
	}
	return ""
}

// upgraded is the machine as it may be once its borgy is this version.
func (m *machine) upgraded() *machine {
	then := &machine{Machine: m.Machine}
	then.Info.Protocol = runner.Protocol
	return then
}

// may says if the machine could run a job again once it gets some, and what it has that doesn't answer for now, such as Docker, does.
func (m *machine) may(s *job.Spec) bool {
	then := m.upgraded()
	then.Paused, then.Info.Lacks = false, nil
	for name := range m.Info.Lacks {
		then.Info.Capabilities = append(slices.Clone(then.Info.Capabilities), name)
		if name == "gpu" {
			then.Info.GPUs = make([]runner.GPU, s.GPU)
		}
	}
	return (s.Machine == "" || s.Machine == m.Name) && then.refuses(s) == ""
}

// fits says if the machine could run a job now. l.mu is locked.
func (m *machine) fits(s *job.Spec) bool {
	return m.runner != nil && (s.Machine == "" || s.Machine == m.Name) && s.CPU <= m.freeCPU && s.Mem <= m.freeMem && s.GPU <= len(m.freeGPUs()) && m.refuses(s) == ""
}

// freeGPUs are the IDs of the GPUs that no job has. l.mu is locked.
func (m *machine) freeGPUs() []string {
	var ids []string
	for _, g := range m.Info.GPUs {
		if !m.busy[g.ID] {
			ids = append(ids, g.ID)
		}
	}
	return ids
}

// take has a job have its share of the machine, or give it back. l.mu is locked.
func (m *machine) take(j *job.Job, take bool) {
	sign := int64(1)
	if take {
		sign = -1
	}
	m.freeCPU += sign * j.Spec.CPU
	m.freeMem += sign * j.Spec.Mem
	if m.busy == nil {
		m.busy = map[string]bool{}
	}
	for _, id := range j.Given.GPUs {
		if take {
			m.busy[id] = true
		} else {
			delete(m.busy, id)
		}
	}
}

// give is what the machine gives to a job that starts. l.mu is locked.
func (m *machine) give(s *job.Spec) job.Given {
	g := job.Given{GPUs: m.freeGPUs()[:s.GPU]}
	for _, v := range s.Volumes {
		if v.Name != "" {
			if g.Volumes == nil {
				g.Volumes = map[string]string{}
			}
			g.Volumes[v.Name] = m.Volumes[v.Name]
		}
	}
	return g
}

// place sets where a job may run, and returns the machines that could, or why none could ever.
func (l *Leader) place(ctx context.Context, s *job.Spec) ([]string, error) {
	names, err := l.places(s)
	if err == nil {
		return names, nil
	}
	// Docker may have started since, or a disk of theirs changed.
	l.refresh(ctx)
	return l.places(s)
}

func (l *Leader) places(s *job.Spec) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.placesNow(s, false)
}

// placesNow is places, with l.mu locked, and with the machines that could once they are upgraded, if later.
func (l *Leader) placesNow(s *job.Spec, later bool) ([]string, error) {
	var names []string
	var reasons []string
	for _, m := range l.machines {
		if s.Machine != "" && s.Machine != m.Name {
			continue
		}
		if later {
			m = m.upgraded()
		}
		if why := m.refuses(s); why != "" {
			reasons = append(reasons, m.Name+": "+why)
			continue
		}
		names = append(names, m.Name)
	}
	if len(names) == 0 && len(reasons) == 0 {
		return nil, api.Refuse(fmt.Errorf("there is no machine %s", s.Machine))
	} else if len(names) == 0 {
		return nil, api.Refuse(fmt.Errorf("no machine could ever run it: %s", strings.Join(reasons, "; ")))
	}
	return names, nil
}

// refresh asks the machines what they have.
func (l *Leader) refresh(ctx context.Context) {
	// More than each of what they ask takes, at worst: NVIDIA's command may need several seconds.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	l.mu.Lock()
	defer l.mu.Unlock()
	var asked sync.WaitGroup
	infos := make([]*runner.Info, len(l.machines))
	machines := slices.Clone(l.machines)
	for i, m := range machines {
		if r := m.runner; r != nil {
			asked.Go(func() {
				if info, err := r.Info(ctx); err == nil {
					infos[i] = &info
				}
			})
		}
	}
	l.mu.Unlock()
	asked.Wait()
	l.mu.Lock()
	for i, m := range machines {
		if infos[i] != nil && !m.removed {
			l.update(m, *infos[i])
		}
	}
}

// update changes what a machine has. l.mu is locked.
func (l *Leader) update(m *machine, info runner.Info) {
	m.freeCPU += info.CPU - m.Info.CPU
	m.freeMem += info.Mem - m.Info.Mem
	m.Info = info
	if err := l.store.SaveMachine(context.WithoutCancel(l.ctx), m.Machine); err != nil {
		slog.Error("write a machine", "name", m.Name, "error", err)
	}
}

// set changes what someone said of a machine, unless it can't be written. l.mu is locked.
func (l *Leader) set(m *machine, changed store.Machine) error {
	if err := l.store.SaveMachine(context.WithoutCancel(l.ctx), changed); err != nil {
		return err
	}
	m.Machine = changed
	return nil
}

// MachineName makes a valid name of a host's.
func MachineName(host string) string {
	host, _, _ = strings.Cut(strings.ToLower(host), ".")
	host = strings.Trim(regexp.MustCompile(`[^a-z0-9_-]+`).ReplaceAllString(host, "-"), "-_")
	return cmp.Or(host[:min(len(host), 40)], "machine")
}

func (l *Leader) named(name string) *machine {
	for _, m := range l.machines {
		if m.Name == name {
			return m
		}
	}
	return nil
}

// add adds a machine, by the name asked, or else by its own, or one close to it. l.mu is locked.
func (l *Leader) add(ctx context.Context, key, asked, own string, info runner.Info) (*machine, error) {
	name := cmp.Or(asked, MachineName(own))
	if !job.ValidName(name) {
		return nil, api.Refuse(fmt.Errorf("%q isn't a name for a machine", name))
	}
	for n := 2; l.named(name) != nil; n++ {
		if asked != "" {
			return nil, api.Refuse(fmt.Errorf("there is a machine %s already", name))
		}
		name = MachineName(own) + "-" + strconv.Itoa(n)
	}
	m := &machine{Machine: store.Machine{Name: name, Key: key, Info: info}, freeCPU: info.CPU, freeMem: info.Mem}
	if err := l.store.SaveMachine(ctx, m.Machine); err != nil {
		return nil, err
	}
	l.machines = append(l.machines, m)
	delete(l.pending, key)
	slog.Info("a machine joins", "name", name, "key", key)
	return m, nil
}

// asks is a machine that asks to join.
type asks struct {
	hello   worker.Hello
	address string
	last    time.Time
}

type invite struct {
	name string
	// client is whether it is for a machine whose commands come here, and not for one that runs jobs.
	client  bool
	expires time.Time
}

// prune forgets the invitations and the machines that ask no more. l.mu is locked.
func (l *Leader) prune() {
	now := time.Now()
	for key, p := range l.pending {
		if now.Sub(p.last) > pendingTime {
			delete(l.pending, key)
		}
	}
	for token, i := range l.invites {
		if now.After(i.expires) {
			delete(l.invites, token)
		}
	}
}

// admit returns the machine that has key, if it may work for this leader, or that it waits for approval.
func (l *Leader) admit(ctx context.Context, key, address string, h worker.Hello) (*machine, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune()
	for _, m := range l.machines {
		if m.Key == key {
			l.update(m, h.Info)
			return m, nil
		}
	}
	if i, ok := l.invites[h.Token]; ok && !i.client {
		m, err := l.add(ctx, key, i.name, h.Name, h.Info)
		if err != nil {
			return nil, err
		}
		delete(l.invites, h.Token)
		return m, nil
	}
	if _, ok := l.pending[key]; !ok && len(l.pending) >= pendingMax {
		return nil, api.Error{Status: http.StatusTooManyRequests, Message: "too many machines ask to join"}
	}
	h.Name = MachineName(h.Name)
	l.pending[key] = &asks{h, address, time.Now()}
	return nil, api.Error{Status: http.StatusAccepted, Message: "the leader waits for someone to approve this machine"}
}

// connect has a worker's connection be the way to ask it about its jobs.
func (l *Leader) connect(w http.ResponseWriter, r *http.Request) {
	key := identity.Peer(r.TLS)
	var h worker.Hello
	// Not as strict as for others: after the leader goes back to an older borgy, it still has to tell the machines to.
	err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&h)
	switch {
	case key == "":
		err = errNoKey
	case r.Header.Get("Upgrade") != worker.Protocol:
		err = api.Error{Status: http.StatusUpgradeRequired, Message: "a worker must ask for " + worker.Protocol}
	case err != nil:
		err = api.Refuse(err)
	}
	var m *machine
	if err == nil {
		m, err = l.admit(r.Context(), key, r.RemoteAddr, h)
	}
	if err != nil {
		api.Answer(w, r, status, nil, err)
		return
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		api.Answer(w, r, status, nil, err)
		return
	}
	conn.SetDeadline(time.Time{})
	fmt.Fprintf(buf, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: %s\r\n%s: %s\r\n%s: %s\r\n\r\n",
		worker.Protocol, worker.NameHeader, m.Name, worker.ClusterHeader, l.store.Cluster)
	if err := buf.Flush(); err != nil {
		conn.Close()
		return
	}
	l.connected(m, conn, r.RemoteAddr)
}

func (l *Leader) connected(m *machine, conn net.Conn, address string) {
	log := slog.With("machine", m.Name, "address", address)
	var c *worker.Client
	closed := make(chan struct{})
	conn = worker.NotifyClose(conn, func() {
		close(closed)
		l.mu.Lock()
		defer l.mu.Unlock()
		if m.runner == worker.Runner(c) {
			m.runner, m.disconnect, m.since = nil, nil, time.Now()
			l.machineAway()
			log.Warn("offline")
		}
	})
	// All requests go on the one connection.
	conns := make(chan net.Conn, 1)
	conns <- conn
	c = worker.NewClient(&http.Transport{
		Protocols: worker.Protocols(),
		HTTP2:     worker.HTTP2,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			select {
			case c := <-conns:
				return c, nil
			default:
				return nil, errors.New("offline")
			}
		},
	}, l.dirs)
	l.mu.Lock()
	if m.removed || l.ctx.Err() != nil {
		l.mu.Unlock()
		conn.Close()
		return
	}
	old := m.disconnect
	m.runner, m.address, m.disconnect = c, address, func() { conn.Close() }
	log.Info("online")
	l.mu.Unlock()
	if old != nil {
		old()
	}
	l.jobs.Go(func() {
		// The first request has HTTP/2 begin, and with it the checks that the machine is there.
		if _, err := c.Info(l.ctx); err != nil {
			log.Warn("the machine doesn't answer", "error", err)
			conn.Close()
			return
		}
		l.mu.Lock()
		l.schedule()
		l.mu.Unlock()
		select {
		case <-l.ctx.Done():
			conn.Close()
		case <-closed:
		}
	})
}

// describe is a machine as others see it. l.mu is locked.
func (l *Leader) describe(m *machine) api.Machine {
	state := api.Offline
	if m.runner != nil {
		state = api.Online
	}
	capabilities := slices.Concat(m.Info.Capabilities, m.Capabilities)
	slices.Sort(capabilities)
	return api.Machine{
		Name: m.Name, Key: m.Key, State: state, Address: m.address,
		CPU: m.Info.CPU, FreeCPU: m.freeCPU, Mem: m.Info.Mem, FreeMem: m.freeMem,
		GPUs: m.Info.GPUs, FreeGPU: len(m.freeGPUs()),
		Capabilities: slices.Compact(capabilities),
		Paused:       m.Paused,
		Version:      m.Info.Version, Next: m.upgrade.next, Problem: m.upgrade.problem,
	}
}

func (l *Leader) listMachines() []api.Machine {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune()
	var machines, pending []api.Machine
	for _, m := range l.machines {
		machines = append(machines, l.describe(m))
	}
	for key, p := range l.pending {
		pending = append(pending, api.Machine{
			Name: p.hello.Name, Key: key, State: api.Pending, Address: p.address,
			CPU: p.hello.Info.CPU, FreeCPU: p.hello.Info.CPU, Mem: p.hello.Info.Mem, FreeMem: p.hello.Info.Mem,
			GPUs: p.hello.Info.GPUs, FreeGPU: len(p.hello.Info.GPUs),
			Capabilities: p.hello.Info.Capabilities, Version: p.hello.Info.Version,
		})
	}
	slices.SortFunc(pending, func(a, b api.Machine) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Key, b.Key)) })
	return append(machines, pending...)
}

// approve approves a machine that asks to join: it connects soon after.
func (l *Leader) approve(ctx context.Context, p api.Approve) (api.Machine, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune()
	var found []string
	for key, a := range l.pending {
		if p.Machine != "" && (a.hello.Name == p.Machine || strings.HasPrefix(p.Machine, "SHA256:") && strings.HasPrefix(key, p.Machine)) {
			found = append(found, key)
		}
	}
	switch len(found) {
	case 0:
		return api.Machine{}, api.Error{Status: http.StatusNotFound, Message: fmt.Sprintf("no machine %q asks to join", p.Machine)}
	case 1:
	default:
		return api.Machine{}, api.Error{Status: http.StatusConflict, Message: "several do: approve one by its key"}
	}
	a := l.pending[found[0]]
	m, err := l.add(ctx, found[0], p.Name, a.hello.Name, a.hello.Info)
	if err != nil {
		return api.Machine{}, err
	}
	return l.describe(m), nil
}

func (l *Leader) setCapabilities(name string, p api.Capabilities) (api.Machine, error) {
	for _, c := range append(slices.Clone(p.Add), p.Remove...) {
		if !job.ValidName(c) {
			return api.Machine{}, api.Refuse(fmt.Errorf("%q isn't the name of a capability", c))
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	m := l.named(name)
	if m == nil {
		return api.Machine{}, noMachine(name)
	}
	for _, c := range p.Remove {
		if !slices.Contains(m.Capabilities, c) {
			return api.Machine{}, api.Refuse(fmt.Errorf("nobody gave %s to %s", c, name))
		}
	}
	changed := m.Machine
	changed.Capabilities = slices.DeleteFunc(slices.Concat(m.Capabilities, p.Add), func(c string) bool { return slices.Contains(p.Remove, c) })
	slices.Sort(changed.Capabilities)
	changed.Capabilities = slices.Compact(changed.Capabilities)
	if err := l.set(m, changed); err != nil {
		return api.Machine{}, err
	}
	l.schedule()
	return l.describe(m), nil
}

// pause has a machine get no more jobs, or some again: those that it has go on.
func (l *Leader) pause(name string, paused bool) (api.Machine, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m := l.named(name)
	if m == nil {
		return api.Machine{}, noMachine(name)
	}
	changed := m.Machine
	changed.Paused = paused
	if err := l.set(m, changed); err != nil {
		return api.Machine{}, err
	}
	l.schedule()
	return l.describe(m), nil
}

func noMachine(name string) error {
	return api.Error{Status: http.StatusNotFound, Message: fmt.Sprintf("there is no machine %s", name)}
}

// remove removes a machine: if force, its jobs are lost.
func (l *Leader) remove(ctx context.Context, name string, force bool) error {
	l.mu.Lock()
	m := l.named(name)
	err := func() error {
		if m == nil {
			return noMachine(name)
		}
		if m.Key == "" {
			return api.Refuse(errors.New("it is the leader's own machine"))
		}
		for _, e := range l.active {
			if e.machine == m && !force {
				if e.job.Service != "" {
					return api.Error{Status: http.StatusConflict, Message: fmt.Sprintf("the service %s runs there: stop it first, or let its job be lost with --force", e.job.Service)}
				}
				return api.Error{Status: http.StatusConflict, Message: fmt.Sprintf("job %s runs there: stop it first, or let its jobs be lost with --force", e.job.ID)}
			}
		}
		for _, s := range l.services {
			if s.on(m) && !force {
				return api.Error{Status: http.StatusConflict, Message: fmt.Sprintf("the service %s is to run there: stop it first, or let it go elsewhere with --force", s.Spec.Name)}
			}
		}
		return l.store.RemoveMachine(ctx, m.Key)
	}()
	if err != nil {
		l.mu.Unlock()
		return err
	}
	m.removed = true
	l.machines = slices.DeleteFunc(l.machines, func(o *machine) bool { return o == m })
	// Its services have to go elsewhere, if they may.
	for _, s := range l.services {
		s.look()
		if s.Machine == name {
			s.Machine = ""
			if err := l.store.SaveService(context.WithoutCancel(ctx), s.Service); err != nil {
				slog.Error("write a service", "service", s.Spec.Name, "error", err)
			}
		}
	}
	disconnect := m.disconnect
	l.mu.Unlock()
	if disconnect != nil {
		disconnect()
	}
	slog.Info("a machine was removed", "name", name)
	return nil
}

// door is where machines come in: nothing listens until someone invites one.
type door struct {
	mu      sync.Mutex
	address string
	ln      net.Listener
	id      *identity.Identity
}

// open listens on address from now on, and the next leader too.
func (l *Leader) open(ctx context.Context, address string) error {
	l.door.mu.Lock()
	defer l.door.mu.Unlock()
	if err := l.openNow(address); err != nil {
		return err
	}
	return l.store.SetListen(ctx, address)
}

// openNow listens on address, unless it does already, rather than where it did: whoever is connected stays so. l.door.mu is locked.
func (l *Leader) openNow(address string) error {
	old := l.door.address
	if old == address {
		return nil
	}
	if l.door.id == nil {
		id, err := identity.Load(filepath.Join(l.home, worker.KeyFile))
		if err != nil {
			return err
		}
		l.door.id = id
	}
	first := l.door.ln == nil
	// One may be in the way of the other.
	inTheWay := !first && portOf(old) == portOf(address)
	if inTheWay {
		l.door.ln.Close()
	}
	ln, err := listen(address)
	if err != nil {
		if inTheWay {
			l.door.address = ""
			if back, err := listen(old); err == nil {
				l.welcome(back, old)
			} else {
				l.jobs.Go(l.keepOpen)
			}
		}
		return err
	}
	if !first {
		l.door.ln.Close()
	} else {
		// They are then there for the machines that join, even without the internet.
		l.jobs.Go(func() { l.builds.Fetch(l.ctx, platform) })
	}
	l.welcome(ln, address)
	return nil
}

// lasting is a listener whose server goes on with the requests that it has once it is closed, until ctx ends.
type lasting struct {
	net.Listener
	ctx context.Context
}

func (l lasting) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if errors.Is(err, net.ErrClosed) {
		<-l.ctx.Done()
	}
	return conn, err
}

// welcome answers those who come to ln, which listens on address. l.door.mu is locked.
func (l *Leader) welcome(ln net.Listener, address string) {
	l.door.address, l.door.ln = address, ln
	slog.Info("listening to machines", "address", ln.Addr(), "key", l.door.id.Key)
	s := &http.Server{Handler: l.outside(l.door.id.Key), ReadTimeout: 10 * time.Second}
	ln = tls.NewListener(lasting{ln, l.ctx}, l.door.id.Server())
	l.jobs.Go(func() {
		if err := api.Serve(l.ctx, ln, s); err != nil {
			slog.Error("listen to machines", "error", err)
		}
	})
}

// listen listens on an address: 0.0.0.0 is only for IPv4, though Go would take it for all.
func listen(address string) (net.Listener, error) {
	network := "tcp"
	if host, _, _ := net.SplitHostPort(address); host == "0.0.0.0" {
		network = "tcp4"
	}
	return net.Listen(network, address)
}

func portOf(address string) string {
	_, port, _ := net.SplitHostPort(address)
	return port
}

// keepOpen listens where the leader is to, if anywhere, once it can: the address may come later, such as a VPN's.
func (l *Leader) keepOpen() {
	for {
		err := func() error {
			l.door.mu.Lock()
			defer l.door.mu.Unlock()
			address, err := l.store.Listen(l.ctx)
			if err != nil || address == "" {
				return err
			}
			return l.openNow(address)
		}()
		if err == nil || l.ctx.Err() != nil {
			return
		}
		slog.Error("listen to machines", "error", err)
		select {
		case <-l.ctx.Done():
			return
		case <-time.After(again):
		}
	}
}

// outside answers what comes from the network: to whoever asks, only borgy itself, and how to install it, and to clients, all that this machine's commands may ask.
func (l *Leader) outside(key string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/connect", l.connect)
	mux.HandleFunc("POST /v1/clients/join", api.Handle(status, l.joinClient))
	mux.Handle("/v1/", l.clientsOnly(l.handler()))
	install := func(w http.ResponseWriter, r *http.Request, command string) {
		// It goes in a script.
		if !regexp.MustCompile(`^[A-Za-z0-9.:\[\]-]+$`).MatchString(r.Host) {
			http.Error(w, "not a host", http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, installScript, r.Host, key, identity.CurlPin(key), command)
	}
	mux.HandleFunc("GET /install", func(w http.ResponseWriter, r *http.Request) { install(w, r, "join") })
	mux.HandleFunc("GET /client", func(w http.ResponseWriter, r *http.Request) { install(w, r, "context add "+l.name()) })
	mux.HandleFunc("GET /borgy/{platform}", func(w http.ResponseWriter, r *http.Request) {
		var f *os.File
		var err error
		if asked := r.PathValue("platform"); asked == platform {
			f, err = os.Open(l.exe)
		} else {
			// The next one who asks may find it, even if this one doesn't wait.
			f, err = l.builds.Open(l.ctx, asked)
			if errors.Is(err, release.ErrNone) {
				http.Error(w, fmt.Sprintf("the leader has no borgy %s for %s: put %s in %s/%s, in its directory (borgy daemon status there says which, and borgy daemon logs why)",
					l.builds.Version, printable(asked), release.File(printable(asked)), buildsDir, l.builds.Version), http.StatusNotFound)
				return
			}
		}
		if err != nil {
			http.Error(w, "can't read it", http.StatusInternalServerError)
			return
		}
		defer f.Close()
		http.ServeContent(w, r, "", time.Time{}, f)
	})
	return mux
}

// platform is this machine's.
const platform = runtime.GOOS + "-" + runtime.GOARCH

// printable is a name without what a terminal shouldn't get.
func printable(s string) string { return strings.Trim(strconv.Quote(s), `"`) }

//go:embed install.sh
var installScript string

// name is the cluster's: that of the leader's machine.
func (l *Leader) name() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.machines[0].Name
}

// invite returns a command that has a machine install borgy from here, and join: to run jobs, or as a client.
func (l *Leader) invite(ctx context.Context, p api.Invite, client bool) (api.Invited, error) {
	if p.Name != "" && !job.ValidName(p.Name) {
		return api.Invited{}, api.Refuse(fmt.Errorf("%q isn't a name for a machine", p.Name))
	}
	if p.Port < 0 || p.Port > 65535 {
		return api.Invited{}, api.Refuse(fmt.Errorf("%d isn't a port", p.Port))
	}
	l.mu.Lock()
	taken := !client && l.named(p.Name) != nil || client && slices.ContainsFunc(l.clients, func(c *clientMachine) bool { return c.Name == p.Name })
	l.mu.Unlock()
	if p.Name != "" && taken {
		return api.Invited{}, api.Refuse(fmt.Errorf("there is another %s already", p.Name))
	}
	listen, err := l.store.Listen(ctx)
	if err != nil {
		return api.Invited{}, err
	}
	on, port, _ := net.SplitHostPort(cmp.Or(listen, ":"+strconv.Itoa(defaultPort)))
	if p.Port != 0 {
		port = strconv.Itoa(p.Port)
	}
	if p.Listen != "" {
		ip := net.ParseIP(p.Listen)
		if ip == nil {
			return api.Invited{}, api.Refuse(fmt.Errorf("%q isn't an IP address to listen on", p.Listen))
		}
		if on = ip.String(); on == "::" {
			on = ""
		}
	}
	listen = net.JoinHostPort(on, port)
	host := cmp.Or(p.Address, on)
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = ""
	}
	if h, other, err := net.SplitHostPort(p.Address); err == nil {
		host, port = h, other
	}
	if host == "" {
		if host, err = address(); err != nil {
			return api.Invited{}, api.Refuse(fmt.Errorf("say where machines find this one with --address: %w", err))
		}
	}
	if !regexp.MustCompile(`^[A-Za-z0-9.:-]+$`).MatchString(host) || strings.Trim(port, "0123456789") != "" {
		return api.Invited{}, api.Refuse(fmt.Errorf("%q isn't an address", p.Address))
	}
	if err := l.open(ctx, listen); err != nil {
		return api.Invited{}, api.Refuse(err)
	}
	token, expires := rand.Text(), time.Now().Add(inviteTime)
	l.mu.Lock()
	l.prune()
	l.invites[token] = invite{p.Name, client, expires}
	l.mu.Unlock()
	path := "install"
	if client {
		path = "client"
	}
	found, key := net.JoinHostPort(host, port), l.door.id.Key
	return api.Invited{
		Command: fmt.Sprintf("curl -fsSk --pinnedpubkey '%s' https://%s/%s | sh -s %s", identity.CurlPin(key), found, path, token),
		Address: found, Key: key, Token: token, Cluster: l.name(),
		Expires: expires,
	}, nil
}

// address is this machine's on the network that it reaches others by: nothing is sent.
func address() (string, error) {
	c, err := net.Dial("udp", "192.0.2.1:9")
	if err != nil {
		return "", err
	}
	defer c.Close()
	host, _, err := net.SplitHostPort(c.LocalAddr().String())
	return host, err
}
