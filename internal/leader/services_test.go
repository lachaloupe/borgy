package leader

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/store"
)

func web(name string) job.ServiceSpec {
	return job.ServiceSpec{Name: name, Job: job.Spec{Image: "i", CPU: 1000}}
}

func run(t *testing.T, l *Leader, spec job.ServiceSpec) {
	t.Helper()
	if _, err := l.runService(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
}

// is waits a little, and returns the service, which must be in state.
func is(t *testing.T, l *Leader, name, state string) api.Service {
	t.Helper()
	time.Sleep(100 * time.Millisecond)
	synctest.Wait()
	s, err := l.getService(name)
	if err != nil || s.State != state {
		t.Errorf("got %+v, %v, want %s", s, err, state)
	}
	if s.Job == nil {
		s.Job = &job.Job{}
	}
	return s
}

func TestServiceRestarts(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		run(t, l, web("web"))
		// It starts again later each time, whatever its exit code.
		var last string
		for i, delay := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
			j := is(t, l, "web", "running").Job
			if j.ID == last {
				t.Fatal("the same job")
			}
			last = j.ID
			f.set(j.ID, runner.Status{Phase: runner.Ended, ExitCode: i % 2})
			is(t, l, "web", "restarting")
			time.Sleep(delay*time.Second - 500*time.Millisecond)
			is(t, l, "web", "restarting")
			time.Sleep(time.Second)
		}
		// Only the last are kept.
		if jobs, err := s.All(t.Context()); err != nil || len(jobs) != keptJobs+1 {
			t.Errorf("%d jobs, %v", len(jobs), err)
		}
		// One that ran for long starts again at once.
		time.Sleep(steady)
		f.set(is(t, l, "web", "running").Job.ID, runner.Status{Phase: runner.Ended})
		time.Sleep(1100 * time.Millisecond)
		j := is(t, l, "web", "running").Job

		// The same again changes nothing, and neither does a port.
		again := web("web")
		run(t, l, again)
		again.Publish = []job.Publish{}
		run(t, l, again)
		if got := is(t, l, "web", "running").Job.ID; got != j.ID {
			t.Error("it restarted for nothing")
		}
		again.Job.Env = []string{"a=b"}
		run(t, l, again)
		time.Sleep(time.Second)
		if got := is(t, l, "web", "running").Job; got.ID == j.ID || len(got.Spec.Env) != 1 {
			t.Errorf("got %+v", got)
		}
		j = is(t, l, "web", "running").Job
		if _, err := l.restartService(t.Context(), "web"); err != nil {
			t.Error(err)
		}
		if got := is(t, l, "web", "running").Job; got.ID == j.ID {
			t.Error("it didn't restart")
		}

		if got, err := l.stopService(t.Context(), "web"); err != nil || got.State != "stopped" || got.Job.State != job.Stopped {
			t.Errorf("got %+v, %v", got, err)
		}
		time.Sleep(time.Hour)
		is(t, l, "web", "stopped")
		if _, err := l.restartService(t.Context(), "web"); err == nil {
			t.Error("restarted one that is stopped")
		}
		if _, err := l.startService(t.Context(), "web"); err != nil {
			t.Error(err)
		}
		j = is(t, l, "web", "running").Job
		if _, err := l.removeService(t.Context(), "web"); err != nil {
			t.Error(err)
		}
		want(t, l, j.ID, job.Stopped)
		if _, err := l.getService("web"); err == nil || len(l.listServices()) != 0 {
			t.Error("it is still there")
		}

		for want, spec := range map[string]job.ServiceSpec{
			"needs a command": {Name: "x"},
			"isn't a name":    web("X"),
			"no machine none": {Name: "x", Job: job.Spec{Image: "i", CPU: 1, Machine: "none"}},
			"can't name its":  {Name: "x", Job: job.Spec{Image: "i", CPU: 1, Machine: "a"}, Move: true},
			"aren't ports":    {Name: "x", Job: job.Spec{Image: "i", CPU: 1}, Publish: []job.Publish{{Port: 1}}},
			"lead to two":     {Name: "x", Job: job.Spec{Image: "i", CPU: 1}, Publish: []job.Publish{{Port: 1, To: 1}, {Port: 1, To: 2}}},
			"an address":      {Name: "x", Job: job.Spec{Image: "i", CPU: 1}, Publish: []job.Publish{{Address: "a", Port: 1, To: 1}}},
		} {
			if _, err := l.runService(t.Context(), spec); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("got %v, want %s", err, want)
			}
		}
	})
}

func TestServiceNextLeader(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		for _, name := range []string{"on", "ends", "off"} {
			run(t, l, web(name))
		}
		on, ends := is(t, l, "on", "running").Job.ID, is(t, l, "ends", "running").Job.ID
		if _, err := l.stopService(t.Context(), "off"); err != nil {
			t.Error(err)
		}
		end()
		f.set(ends, runner.Status{Phase: runner.Ended, ExitCode: 1})

		l, end = lead(t, s, f)
		defer end()
		if got := is(t, l, "on", "running").Job.ID; got != on {
			t.Error("its job didn't go on")
		}
		is(t, l, "off", "stopped")
		time.Sleep(3 * time.Second)
		if got := is(t, l, "ends", "running").Job.ID; got == ends {
			t.Error("the same job")
		}
		if len(f.starts) != 4 {
			t.Errorf("%d jobs", len(f.starts))
		}
	})
}

// cut has a machine be offline, or online again.
func cut(l *Leader, m *machine, r *fake) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r == nil {
		m.runner, m.since = nil, time.Now()
		l.machineAway()
		return
	}
	m.runner = r
	m.disconnect = func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.down = true
	}
	l.schedule()
}

func TestServiceMoves(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.info.CPU = 1000
		l, end := lead(t, s, f)
		defer func() { end() }()
		a, b := newFake(), newFake()
		ma := join(t, l, "a", a, a.info)
		mb := join(t, l, "b", nil, b.info)
		// A job takes all of the leader's.
		submit(t, l, 1000, 0)
		stays, moves := web("stays"), web("moves")
		moves.Move = true
		run(t, l, stays)
		run(t, l, moves)
		if s := is(t, l, "stays", "running"); s.Job.Machine != "a" || s.Service.Machine != "a" {
			t.Errorf("got %+v", s)
		}
		first := is(t, l, "moves", "running").Job

		// One that stays starts again on its machine, even if another is free.
		cut(l, mb, b)
		a.set(is(t, l, "stays", "running").Job.ID, runner.Status{Phase: runner.Ended})
		time.Sleep(2 * time.Second)
		if s := is(t, l, "stays", "running"); s.Job.Machine != "a" {
			t.Errorf("got %+v", s)
		}

		// A machine that only restarts keeps both.
		cut(l, ma, nil)
		time.Sleep(moveAfter / 2)
		is(t, l, "moves", "offline")
		cut(l, ma, a)
		time.Sleep(moveAfter)
		if got := is(t, l, "moves", "running").Job.ID; got != first.ID {
			t.Error("it moved")
		}
		// The next leader waits as long.
		end()
		l, end = lead(t, s, f)
		cut(l, l.named("b"), b)
		time.Sleep(moveAfter - time.Second)
		is(t, l, "moves", "offline")
		time.Sleep(2 * time.Second)
		if got := is(t, l, "moves", "running").Job; got.Machine != "b" || got.ID == first.ID {
			t.Errorf("got %+v", got)
		}
		is(t, l, "stays", "offline")
		if n := a.starts[first.ID]; n != 1 {
			t.Errorf("%d starts", n)
		}
		// Back, the machine has the job that moved stop, and the other go on.
		cut(l, l.named("a"), a)
		want(t, l, first.ID, job.Stopped)
		is(t, l, "stays", "running")
		if got := is(t, l, "moves", "running").Job; got.Machine != "b" {
			t.Errorf("got %+v", got)
		}

		// A machine that is removed holds nothing back.
		if err := l.remove(t.Context(), "a", false); err == nil || !strings.Contains(err.Error(), "the service stays") {
			t.Errorf("got %v", err)
		}
		if err := l.remove(t.Context(), "a", true); err != nil {
			t.Error(err)
		}
		time.Sleep(10 * time.Second)
		if got := is(t, l, "stays", "running"); got.Service.Machine != "b" {
			t.Errorf("got %+v", got)
		}
		// One that names its machine has nowhere to go.
		named := web("named")
		named.Job.Machine = "b"
		run(t, l, named)
		is(t, l, "named", "running")
		if err := l.remove(t.Context(), "b", true); err != nil {
			t.Error(err)
		}
		time.Sleep(10 * time.Second)
		if got := is(t, l, "named", "queued"); !strings.Contains(got.Problem, "no machine b") {
			t.Errorf("got %+v", got)
		}
	})
}

func TestPublish(t *testing.T) {
	f := newFake()
	l, end := lead(t, open(t), f)
	defer end()
	says := func(port int, want string) {
		t.Helper()
		var got string
		for range 200 {
			got = ""
			if c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port))); err == nil {
				io.WriteString(c, "hello")
				c.(*net.TCPConn).CloseWrite()
				answer, _ := io.ReadAll(c)
				c.Close()
				got = string(answer)
			}
			if got == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Errorf("port %d: got %q, want %q", port, got, want)
	}
	a, b := freePort(t), freePort(t)
	spec := web("web")
	spec.Publish = []job.Publish{{Address: "127.0.0.1", Port: a, To: 80}}
	run(t, l, spec)
	says(a, "80:hello")
	// Another can't have it.
	other := web("other")
	other.Publish = []job.Publish{{Address: "127.0.0.1", Port: b, To: 1}, {Address: "127.0.0.1", Port: a, To: 2}}
	if _, err := l.runService(t.Context(), other); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("got %v", err)
	}
	says(b, "")
	if len(l.listServices()) != 1 {
		t.Error("it is there")
	}
	// The same port, to another.
	spec.Publish[0].To = 81
	spec.Publish = []job.Publish{{Port: a, To: 81}, {Address: "127.0.0.1", Port: b, To: 82}}
	run(t, l, spec)
	says(a, "81:hello")
	says(b, "82:hello")
	// A change that fails leaves it as it was.
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	bad := spec
	bad.Publish = []job.Publish{{Address: "127.0.0.1", Port: taken.Addr().(*net.TCPAddr).Port, To: 1}}
	if _, err := l.runService(t.Context(), bad); err == nil {
		t.Error("published on a port that is taken")
	}
	says(a, "81:hello")
	// Nor does it cut who is connected.
	l.mu.Lock()
	was := l.services["web"].fronts[net.JoinHostPort("", strconv.Itoa(a))]
	l.mu.Unlock()
	if _, err := l.runService(t.Context(), bad); err == nil {
		t.Error("published on a port that is taken")
	}
	l.mu.Lock()
	if now := l.services["web"].fronts[net.JoinHostPort("", strconv.Itoa(a))]; was == nil || now != was {
		t.Error("it was closed")
	}
	l.mu.Unlock()
	// Not even if it would listen on the same port, on another address.
	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(a)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	got := make([]byte, 7)
	if _, err := io.ReadFull(conn, got[:3]); err != nil || string(got[:3]) != "81:" {
		t.Errorf("got %q, %v", got, err)
	}
	bad.Publish = append([]job.Publish{{Address: "127.0.0.1", Port: a, To: 1}}, bad.Publish...)
	if _, err := l.runService(t.Context(), bad); err == nil {
		t.Error("published on a port that is taken")
	}
	io.WriteString(conn, "still")
	if _, err := io.ReadFull(conn, got[:5]); err != nil || string(got[:5]) != "still" {
		t.Errorf("got %q, %v", got, err)
	}
	says(a, "81:hello")
	if _, err := l.stopService(t.Context(), "web"); err != nil {
		t.Error(err)
	}
	says(a, "")
	if _, err := l.startService(t.Context(), "web"); err != nil {
		t.Error(err)
	}
	says(b, "82:hello")
}

// A job that waits for a machine doesn't hold its service there for ever.
func TestServiceWaits(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		a := newFake()
		off := join(t, l, "off", nil, a.info)
		on := web("web")
		on.Job.Machine = "off"
		run(t, l, on)
		if got := is(t, l, "web", "queued"); got.Problem != "off is offline" {
			t.Errorf("got %+v", got)
		}
		run(t, l, web("web"))
		if got := is(t, l, "web", "running"); got.Job.Machine != l.name() {
			t.Errorf("got %+v", got)
		}
		if _, err := l.removeService(t.Context(), "web"); err != nil {
			t.Error(err)
		}

		// Its machine goes while the next job waits for it, for good.
		cut(l, off, a)
		on.Name = "pinned"
		run(t, l, on)
		is(t, l, "pinned", "running")
		on.Job.Machine = ""
		run(t, l, on)
		first := is(t, l, "pinned", "running")
		if first.Service.Machine != "off" {
			t.Errorf("got %+v", first)
		}
		l.mu.Lock()
		off.runner.(*fake).set(first.Job.ID, runner.Status{Phase: runner.Ended})
		l.mu.Unlock()
		time.Sleep(500 * time.Millisecond)
		cut(l, off, nil)
		time.Sleep(time.Second)
		is(t, l, "pinned", "queued")
		if err := l.remove(t.Context(), "off", true); err != nil {
			t.Error(err)
		}
		if got := is(t, l, "pinned", "running"); got.Job.Machine != l.name() {
			t.Errorf("got %+v", got)
		}
	})
}

// A job that a service left on a machine that is away holds back neither it nor the next of its name.
func TestServiceLeftBehind(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		a := newFake()
		m := join(t, l, "a", a, a.info)
		spec := web("web")
		spec.Job.Needs, spec.Move = []string{"docker"}, true
		f.mu.Lock()
		f.info.CPU = 500
		f.mu.Unlock()
		l.refresh(t.Context())
		run(t, l, spec)
		if got := is(t, l, "web", "running"); got.Job.Machine != "a" {
			t.Errorf("got %+v", got)
		}
		cut(l, m, nil)
		f.mu.Lock()
		f.info.CPU = 4000
		f.mu.Unlock()
		l.refresh(t.Context())
		time.Sleep(moveAfter + again)
		if got := is(t, l, "web", "running"); got.Job.Machine != l.name() {
			t.Errorf("got %+v", got)
		}
		if _, err := l.removeService(t.Context(), "web"); err != nil {
			t.Error(err)
		}
		run(t, l, web("web"))
		if got := is(t, l, "web", "running"); got.Job.Machine != l.name() {
			t.Errorf("got %+v", got)
		}
	})
}

// Docker may start after borgy, and a change that can't be written changes nothing.
func TestServiceLateDocker(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		run(t, l, web("web"))
		first := is(t, l, "web", "running").Job.ID
		end()
		f.set(first, runner.Status{Phase: runner.Ended})
		f.info.Capabilities = nil
		l, end = lead(t, s, f)
		defer end()
		time.Sleep(5 * time.Second)
		if got := is(t, l, "web", "queued"); !strings.Contains(got.Problem, "needs docker") {
			t.Errorf("got %+v", got)
		}
		f.mu.Lock()
		f.info.Capabilities = []string{"docker"}
		f.mu.Unlock()
		time.Sleep(again)
		is(t, l, "web", "running")

		gone, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := l.stopService(gone, "web"); err == nil {
			t.Error("stopped without writing it")
		}
		time.Sleep(time.Minute)
		is(t, l, "web", "running")
	})
}

func TestLoops(t *testing.T) {
	l, end := lead(t, open(t), newFake())
	defer end()
	port := freePort(t)
	spec := job.ServiceSpec{Name: "web", Job: job.Spec{Command: []string{"x"}, CPU: 1}, Publish: []job.Publish{{Port: port, To: port}}}
	if _, err := l.runService(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "can't both listen") {
		t.Errorf("got %v", err)
	}
	spec.Job.Needs = []string{"docker"}
	if _, err := l.runService(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "can't both listen") {
		t.Errorf("it may run here: got %v", err)
	}
	// Another service's port is known only once it runs.
	spec.Publish[0].To++
	run(t, l, spec)
	l.mu.Lock()
	m := l.machines[0]
	if !l.loops(&spec.Job, m, port) || l.loops(&spec.Job, m, port+1) || l.loops(&job.Spec{Image: "i"}, m, port) || l.loops(&spec.Job, &machine{}, port) {
		t.Error("it is wrong about which come back")
	}
	l.mu.Unlock()
}

// A service goes where someone sends it, and otherwise stays, whatever its machine lacks for now.
func TestServiceStays(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		a := newFake()
		m := join(t, l, "a", a, a.info)
		spec := web("web")
		spec.Job.Machine = "a"
		run(t, l, spec)
		is(t, l, "web", "running")
		spec.Job.Machine, spec.Job.Env = "", []string{"a=b"}
		l.mu.Lock()
		m.Info.Capabilities, m.Info.Lacks = nil, map[string]string{"docker": "docker sleeps"}
		l.mu.Unlock()
		run(t, l, spec)
		time.Sleep(time.Second)
		if got := is(t, l, "web", "queued"); got.Service.Machine != "a" || !strings.Contains(got.Problem, "docker sleeps") {
			t.Errorf("got %+v", got)
		}
		time.Sleep(2 * again)
		if got := is(t, l, "web", "running"); got.Job.Machine != "a" {
			t.Errorf("got %+v", got)
		}
		// What it can never do is another matter.
		if spec.Job.Needs = []string{"tv"}; m.may(&spec.Job) {
			t.Error("it has a tv")
		}
		spec.Job.Needs = nil

		cut(l, m, nil)
		spec.Job.Machine = l.name()
		run(t, l, spec)
		if got := is(t, l, "web", "running"); got.Job.Machine != l.name() {
			t.Errorf("got %+v", got)
		}
		// One of another version says so.
		l.mu.Lock()
		m.Info.Protocol = 0
		l.mu.Unlock()
		if _, err := l.submit(t.Context(), job.Spec{Image: "i", CPU: 1, Machine: "a"}); err == nil || !strings.Contains(err.Error(), "too old") {
			t.Errorf("got %v", err)
		}
	})
}

// The next leader doesn't take a machine that has yet to connect for one that is away.
func TestServiceStopsAcrossLeaders(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.info.CPU = 500
		l, end := lead(t, s, f)
		a := newFake()
		join(t, l, "a", a, a.info)
		spec := web("web")
		spec.Move = true
		run(t, l, spec)
		first := is(t, l, "web", "running").Job
		// It is asked to stop, and the leader ends before it does.
		end()
		first.Stop = true
		if err := s.Update(t.Context(), *first); err != nil {
			t.Fatal(err)
		}
		f.info.CPU = 4000
		l, end = lead(t, s, f)
		defer end()
		if got := is(t, l, "web", "offline"); got.Job.ID != first.ID {
			t.Errorf("another runs already: %+v", got)
		}
		cut(l, l.named("a"), a)
		time.Sleep(5 * time.Second)
		if got := is(t, l, "web", "running"); got.Job.ID == first.ID {
			t.Errorf("got %+v", got)
		}
		want(t, l, first.ID, job.Stopped)
	})
}

// A machine that is offline, and could, doesn't keep the leader from asking those that are online.
func TestLookAgain(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.info.Capabilities = nil
		l, end := lead(t, s, f)
		defer end()
		a := newFake()
		m := join(t, l, "a", a, a.info)
		spec := web("web")
		spec.Move = true
		run(t, l, spec)
		is(t, l, "web", "running")
		cut(l, m, nil)
		j, err := l.submit(t.Context(), job.Spec{Image: "i", CPU: 1})
		if err != nil {
			t.Fatal(err)
		}
		want(t, l, j.ID, job.Queued)
		f.mu.Lock()
		f.info.Capabilities = []string{"docker"}
		f.mu.Unlock()
		if j := want(t, l, j.ID, job.Running); j.Machine != l.name() {
			t.Errorf("got %+v", j)
		}
		f.mu.Lock()
		f.info.Capabilities = nil
		f.mu.Unlock()
		l.refresh(t.Context())
		time.Sleep(moveAfter)
		is(t, l, "web", "offline")
		f.mu.Lock()
		f.info.Capabilities = []string{"docker"}
		f.mu.Unlock()
		time.Sleep(3 * again)
		if got := is(t, l, "web", "running"); got.Job.Machine != l.name() {
			t.Errorf("got %+v", got)
		}
	})
}

// A service keeps its GPU from one job to the next, and gives it back once it is stopped.
func TestServiceKeepsItsShare(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.info.GPUs = []runner.GPU{{ID: "g"}}
		l, end := lead(t, s, f)
		spec := web("web")
		spec.Job.GPU = 1
		run(t, l, spec)
		is(t, l, "web", "running")
		j, err := l.submit(t.Context(), job.Spec{Image: "i", CPU: 1, GPU: 1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.restartService(t.Context(), "web"); err != nil {
			t.Error(err)
		}
		is(t, l, "web", "running")
		spec.Job.Env = []string{"a=b"}
		run(t, l, spec)
		time.Sleep(time.Second)
		crashed := is(t, l, "web", "running").Job.ID
		f.set(crashed, runner.Status{Phase: runner.Ended, ExitCode: 1})
		is(t, l, "web", "restarting")
		time.Sleep(2 * time.Second)
		next := is(t, l, "web", "running").Job.ID
		want(t, l, j.ID, job.Queued)
		// It ends while there is no leader: the next one has another take its place first.
		end()
		f.set(next, runner.Status{Phase: runner.Ended})
		l, end = lead(t, s, f)
		defer end()
		time.Sleep(3 * time.Second)
		is(t, l, "web", "running")
		want(t, l, j.ID, job.Queued)
		if _, err := l.stopService(t.Context(), "web"); err != nil {
			t.Error(err)
		}
		want(t, l, j.ID, job.Running)
		f.set(j.ID, runner.Status{Phase: runner.Ended})
		want(t, l, j.ID, job.Succeeded)
		if m := l.machines[0]; m.freeCPU != m.Info.CPU || m.freeMem != m.Info.Mem || len(m.busy) != 0 {
			t.Errorf("not all of it is free: %+v", m)
		}
	})
}

// What a leader that died between two writes leaves, the next one sets right.
func TestServiceHalfWritten(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.info.GPUs = []runner.GPU{{ID: "g"}}
		l, end := lead(t, s, f)
		defer func() { end() }()
		run(t, l, web("pinned"))
		run(t, l, web("removed"))
		moved := web("moved")
		moved.Move = true
		run(t, l, moved)
		removed := is(t, l, "removed", "running").Job
		old := is(t, l, "moved", "running").Job
		is(t, l, "pinned", "running")
		// These wait for the GPU, the service last.
		busy, err := l.submit(t.Context(), job.Spec{Image: "i", CPU: 1, GPU: 1})
		if err != nil {
			t.Fatal(err)
		}
		want(t, l, busy.ID, job.Running)
		waits, err := l.submit(t.Context(), job.Spec{Image: "i", CPU: 1, GPU: 1})
		if err != nil {
			t.Fatal(err)
		}
		gpu := web("gpu")
		gpu.Job.CPU, gpu.Job.GPU = 1, 1
		run(t, l, gpu)
		is(t, l, "gpu", "queued")
		end()

		pinned, err := s.Services(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		pinned[0].Machine = ""
		old.Stop = true
		later := job.Job{ID: "later", Service: "moved", Spec: moved.Job, State: job.Failed, Created: time.Now()}
		if err := errors.Join(s.SaveService(t.Context(), pinned[0]), s.RemoveService(t.Context(), "removed"), s.Update(t.Context(), *old), s.Add(t.Context(), later)); err != nil {
			t.Fatal(err)
		}
		l, end = lead(t, s, f)
		if got := is(t, l, "pinned", "running"); got.Service.Machine != l.name() {
			t.Errorf("got %+v", got)
		}
		want(t, l, removed.ID, job.Stopped)
		if got := is(t, l, "moved", "running"); got.Job.ID == old.ID {
			t.Errorf("got %+v", got)
		}
		f.set(busy.ID, runner.Status{Phase: runner.Ended})
		is(t, l, "gpu", "running")
		want(t, l, waits.ID, job.Queued)
	})
}

// Between two of its jobs, a service still has its machine and its volumes.
func TestServiceBetweenJobs(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		a := newFake()
		join(t, l, "a", a, a.info)
		if _, err := l.addVolume("data", api.VolumeAdd{Machine: "a", Dir: "/data"}); err != nil {
			t.Fatal(err)
		}
		spec := web("web")
		spec.Job.Volumes = []job.Volume{{Name: "data", At: "/data"}}
		run(t, l, spec)
		a.set(is(t, l, "web", "running").Job.ID, runner.Status{Phase: runner.Ended})
		is(t, l, "web", "restarting")
		if err := l.remove(t.Context(), "a", false); err == nil || !strings.Contains(err.Error(), "web is to run there") {
			t.Errorf("got %v", err)
		}
		if _, err := l.removeVolume("data", api.VolumeRemove{}); err == nil || !strings.Contains(err.Error(), "web uses it") {
			t.Errorf("got %v", err)
		}
		if _, err := l.stopService(t.Context(), "web"); err != nil {
			t.Error(err)
		}
		if _, err := l.removeVolume("data", api.VolumeRemove{}); err != nil {
			t.Error(err)
		}
		if err := l.remove(t.Context(), "a", false); err != nil {
			t.Error(err)
		}
	})
}

// Services that wait for the same thing get it in turn, whatever the leader.
func TestServicesInTurn(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.info.GPUs = []runner.GPU{{ID: "g"}}
		l, end := lead(t, s, f)
		defer func() { end() }()
		for _, name := range []string{"a", "b", "c"} {
			spec := web(name)
			spec.Job.GPU = 1
			run(t, l, spec)
		}
		is(t, l, "a", "running")
		// It goes before those that wait for what it has.
		if _, err := l.restartService(t.Context(), "a"); err != nil {
			t.Error(err)
		}
		is(t, l, "a", "running")
		for i, name := range []string{"a", "b"} {
			if i == 1 {
				end()
				l, end = lead(t, s, f)
			}
			if _, err := l.stopService(t.Context(), name); err != nil {
				t.Error(err)
			}
			next := []string{"b", "c"}[i]
			is(t, l, next, "running")
		}
	})
}

// A leader that ends just after a machine was removed doesn't have the next one keep a service there.
func TestServiceMachineRemoved(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		for _, saved := range []string{"", "a"} {
			l, end := lead(t, s, f)
			a := newFake()
			m := join(t, l, "a", a, a.info)
			spec := web("web" + saved)
			spec.Job.Machine = "a"
			run(t, l, spec)
			is(t, l, spec.Name, "running")
			spec.Job.Machine = ""
			run(t, l, spec)
			key := m.Key
			end()
			all, err := s.Services(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			last := all[len(all)-1]
			last.Machine = saved
			if err := errors.Join(s.SaveService(t.Context(), last), s.RemoveMachine(t.Context(), key)); err != nil {
				t.Fatal(err)
			}
			l, end = lead(t, s, f)
			time.Sleep(10 * time.Second)
			if got := is(t, l, spec.Name, "running"); got.Service.Machine != l.name() || got.Job.Machine != l.name() {
				t.Errorf("got %+v", got)
			}
			end()
		}
	})
}

// Who restarts a service doesn't wait for the machine that it left.
func TestRestartMoves(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.info.CPU = 500
		l, end := lead(t, s, f)
		defer end()
		a, b := newFake(), newFake()
		m := join(t, l, "a", a, a.info)
		spec := web("web")
		spec.Move = true
		run(t, l, spec)
		is(t, l, "web", "running")
		join(t, l, "b", b, b.info)
		cut(l, m, nil)
		began := time.Now()
		got, err := l.restartService(t.Context(), "web")
		if took := time.Since(began); err != nil || got.Job == nil || got.Job.Machine != "b" || took > moveAfter+time.Second {
			t.Errorf("got %+v, %v after %s", got, err, took)
		}
	})
}

// A service that may move stays as long as it can, whatever the leader.
func TestMovesOnlyIfNeeded(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer func() { end() }()
		a := newFake()
		join(t, l, "a", a, a.info)
		busy, err := l.submit(t.Context(), job.Spec{Image: "i", CPU: f.info.CPU, Machine: l.name()})
		if err != nil {
			t.Fatal(err)
		}
		want(t, l, busy.ID, job.Running)
		spec := web("web")
		spec.Move = true
		run(t, l, spec)
		is(t, l, "web", "running")
		if _, err := l.stop(t.Context(), busy.ID); err != nil {
			t.Error(err)
		}
		for range 2 {
			if got, err := l.restartService(t.Context(), "web"); err != nil || got.Job.Machine != "a" {
				t.Errorf("got %+v, %v", got, err)
			}
			is(t, l, "web", "running")
			end()
			l, end = lead(t, s, f)
			cut(l, l.named("a"), a)
			time.Sleep(5 * time.Second)
		}
	})
}

// A service that can't start on a machine tries another, and stays where it runs.
func TestServiceStartsElsewhere(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.start = errors.New("no such image")
		l, end := lead(t, s, f)
		defer end()
		a := newFake()
		join(t, l, "a", a, a.info)
		run(t, l, web("web"))
		time.Sleep(5 * time.Second)
		if got := is(t, l, "web", "running"); got.Service.Machine != "a" || got.Job.Machine != "a" {
			t.Errorf("got %+v", got)
		}
		// One that ends at once ran too.
		a.set(is(t, l, "web", "running").Job.ID, runner.Status{Phase: runner.Ended, Started: time.Now(), Ended: time.Now()})
		time.Sleep(5 * time.Second)
		if got := is(t, l, "web", "running"); got.Job.Machine != "a" {
			t.Errorf("got %+v", got)
		}
	})
}

// A service that is to move goes before the jobs that wait, even if no machine has room yet.
func TestMovesFirst(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.info.CPU = 1000
		l, end := lead(t, s, f)
		defer end()
		busy := submit(t, l, 1000, 0)
		want(t, l, busy, job.Running)
		a := newFake()
		m := join(t, l, "a", a, a.info)
		spec := web("web")
		spec.Move, spec.Job.CPU = true, 1000
		run(t, l, spec)
		is(t, l, "web", "running")
		cut(l, m, nil)
		waits := submit(t, l, 1000, 0)
		time.Sleep(moveAfter + time.Second)
		is(t, l, "web", "queued")
		f.set(busy, runner.Status{Phase: runner.Ended})
		time.Sleep(time.Second)
		if got := is(t, l, "web", "running"); got.Job.Machine != l.name() {
			t.Errorf("got %+v", got)
		}
		want(t, l, waits, job.Queued)
	})
}

// To say again how a service is, while it starts, doesn't tie it to a machine where it may not.
func TestServiceAgainWhileStarting(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		run(t, l, web("web"))
		is(t, l, "web", "running")
		for _, state := range []job.State{job.Starting, job.Running} {
			l.mu.Lock()
			v := l.services["web"]
			v.Machine, v.current.job.State = "", state
			l.mu.Unlock()
			run(t, l, web("web"))
			if got := is(t, l, "web", string(state)).Service.Machine; (got != "") != (state == job.Running) {
				t.Errorf("%s: stays on %q", state, got)
			}
		}
	})
}

// A service that can't start on two machines tries the third.
func TestServiceTriesAll(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.start = errors.New("no such image")
		l, end := lead(t, s, f)
		defer end()
		a, b := newFake(), newFake()
		a.start, b.start = f.start, f.start
		join(t, l, "a", a, a.info)
		join(t, l, "b", b, b.info)
		run(t, l, web("web"))
		time.Sleep(10 * time.Second)
		// In turn, however many times.
		b.mu.Lock()
		b.start = nil
		b.mu.Unlock()
		time.Sleep(4 * maxDelay)
		if got := is(t, l, "web", "running"); got.Service.Machine != "b" {
			t.Errorf("got %+v", got)
		}
	})
}

// A service that may move waits for its machine between two jobs too, and goes back there after one that never started.
func TestMoveWaitsBetweenJobs(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		info := f.info
		f.info.CPU = 500
		l, end := lead(t, s, f)
		defer func() { end() }()
		a := newFake()
		m := join(t, l, "a", a, a.info)
		spec := web("web")
		spec.Move, spec.Job.CPU = true, 1000
		run(t, l, spec)
		is(t, l, "web", "running")
		f.mu.Lock()
		f.info = info
		f.mu.Unlock()
		l.refresh(t.Context())
		// The job ends first, as when the machine restarts.
		reboot := func() {
			t.Helper()
			a.set(is(t, l, "web", "running").Job.ID, runner.Status{Phase: runner.Ended, Started: time.Now(), Ended: time.Now()})
			is(t, l, "web", "restarting")
			cut(l, m, nil)
		}
		reboot()
		time.Sleep(moveAfter / 2)
		is(t, l, "web", "queued")
		cut(l, m, a)
		time.Sleep(time.Second)
		if got := is(t, l, "web", "running"); got.Job.Machine != "a" {
			t.Errorf("got %+v", got)
		}
		// One that had to wait, and was replaced, never ran.
		busy := submit(t, l, 3000, 0)
		j, err := l.submit(t.Context(), job.Spec{Image: "i", CPU: 3000, Machine: "a"})
		if err != nil {
			t.Fatal(err)
		}
		want(t, l, busy, job.Running)
		want(t, l, j.ID, job.Running)
		spec.Job.CPU = 2000
		run(t, l, spec)
		time.Sleep(time.Second)
		is(t, l, "web", "queued")
		spec.Job.CPU = 1000
		run(t, l, spec)
		time.Sleep(time.Second)
		if got := is(t, l, "web", "running"); got.Job.Machine != "a" {
			t.Errorf("got %+v", got)
		}
		// The next leader remembers, and gives up in time.
		reboot()
		end()
		l, end = lead(t, s, f)
		time.Sleep(moveAfter - 5*time.Second)
		is(t, l, "web", "queued")
		time.Sleep(10 * time.Second)
		if got := is(t, l, "web", "running"); got.Job.Machine != l.name() {
			t.Errorf("got %+v", got)
		}
	})
}

// A mistake in a service that is then put right doesn't have it leave its machine.
func TestServicePutRight(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		spec := web("web")
		spec.Move = true
		run(t, l, spec)
		is(t, l, "web", "running")
		a := newFake()
		a.start = errors.New("no such image")
		join(t, l, "a", a, a.info)
		fails := func(err error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.start = err
		}
		fails(a.start)
		spec.Job.Image = "mistake"
		run(t, l, spec)
		time.Sleep(500 * time.Millisecond)
		is(t, l, "web", "restarting")
		fails(nil)
		a.mu.Lock()
		a.start = nil
		a.mu.Unlock()
		spec.Job.Image = "i"
		run(t, l, spec)
		if got := is(t, l, "web", "running"); got.Job.Machine != l.name() {
			t.Errorf("got %+v", got)
		}
	})
}
