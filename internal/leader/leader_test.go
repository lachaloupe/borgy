package leader

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/store"
)

// fake is a runner whose jobs end when the test says.
type fake struct {
	mu     sync.Mutex
	jobs   map[string]runner.Status
	starts map[string]int
	// down has it not answer, start has jobs fail to start, and crash has them leave nothing.
	down, crash bool
	start       error
	info        runner.Info
}

// newFake runs jobs on a machine with 4 CPUs and 100 bytes of memory.
func newFake() *fake {
	return &fake{jobs: map[string]runner.Status{}, starts: map[string]int{}, info: runner.Info{CPU: 4000, Mem: 100}}
}

func (f *fake) set(id string, s runner.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs[id] = s
}

func (f *fake) Info(context.Context) (runner.Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.info, nil
}

func (f *fake) Start(_ context.Context, j job.Job) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts[j.ID]++
	if f.start == nil && !f.crash {
		f.jobs[j.ID] = runner.Status{Phase: runner.Running}
	}
	return f.start
}

func (f *fake) Status(_ context.Context, j job.Job) (runner.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return runner.Status{}, runner.ErrUnavailable
	}
	return f.jobs[j.ID], nil
}

func (f *fake) Wait(ctx context.Context, j job.Job) error {
	for {
		if s, err := f.Status(ctx, j); err != nil || s.Phase != runner.Running {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
}

func (f *fake) Stop(_ context.Context, j job.Job) error {
	f.set(j.ID, runner.Status{Phase: runner.Ended, ExitCode: 143})
	return nil
}

func (f *fake) Collect(context.Context, job.Job) error { return errors.New("no output") }

// Remove fails if there is no job, or else forgets it.
func (f *fake) Remove(_ context.Context, j job.Job) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return runner.ErrUnavailable
	}
	if _, ok := f.jobs[j.ID]; !ok {
		return errors.New("nothing to remove")
	}
	delete(f.jobs, j.ID)
	return nil
}

// lead starts a leader.
func lead(t *testing.T, s *store.Store, f *fake) (l *Leader, end func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	l = &Leader{store: s, runner: f, retry: time.Second}
	if err := l.start(ctx); err != nil {
		t.Fatal(err)
	}
	return l, func() {
		cancel()
		l.jobs.Wait()
	}
}

func open(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func submit(t *testing.T, l *Leader, cpu, mem int64) string {
	t.Helper()
	j, err := l.submit(t.Context(), job.Spec{Command: []string{"x"}, CPU: cpu, Mem: mem})
	if err != nil {
		t.Fatal(err)
	}
	return j.ID
}

func want(t *testing.T, l *Leader, id string, state job.State) job.Job {
	t.Helper()
	time.Sleep(10 * time.Second)
	synctest.Wait()
	j, _, err := l.find(t.Context(), id)
	if err != nil || j.State != state {
		t.Errorf("got %+v, %v, want %s", j, err, state)
	}
	return j
}

// check runs f with a clock that only advances when nothing else does.
func check(t *testing.T, f func(t *testing.T, s *store.Store, r *fake)) {
	s := open(t)
	synctest.Test(t, func(t *testing.T) { f(t, s, newFake()) })
}

func TestPlacement(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		a := submit(t, l, 3000, 10)
		large := submit(t, l, 3500, 10)
		small := submit(t, l, 1000, 90)
		memory := submit(t, l, 100, 1)
		want(t, l, a, job.Running)
		want(t, l, large, job.Queued)
		want(t, l, small, job.Running)
		want(t, l, memory, job.Queued)
		f.set(a, runner.Status{Phase: runner.Ended})
		want(t, l, a, job.Succeeded)
		want(t, l, large, job.Queued)
		f.set(small, runner.Status{Phase: runner.Ended, ExitCode: 2})
		if j := want(t, l, small, job.Failed); j.ExitCode != 2 {
			t.Errorf("got %+v", j)
		}
		want(t, l, large, job.Running)
		want(t, l, memory, job.Running)
		for _, spec := range []job.Spec{{Command: []string{"x"}, CPU: 4001}, {Command: []string{"x"}, CPU: 1, Mem: 101}, {}} {
			if _, err := l.submit(t.Context(), spec); err == nil {
				t.Errorf("submitted %+v", spec)
			}
		}
	})
}

func TestStop(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		running, waiting := submit(t, l, 4000, 0), submit(t, l, 4000, 0)
		want(t, l, running, job.Running)
		for _, id := range []string{waiting, running, running} {
			if j, err := l.stop(t.Context(), id); err != nil || j.State != job.Stopped {
				t.Errorf("got %+v, %v", j, err)
			}
		}
		if f.starts[waiting] != 0 {
			t.Error("a job that was stopped before it started did start")
		}
		if l.freeCPU != l.info.CPU {
			t.Errorf("%d of %d CPUs are free", l.freeCPU, l.info.CPU)
		}
	})
}

func TestNextLeader(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		goesOn, ends, gone := submit(t, l, 1000, 0), submit(t, l, 1000, 0), submit(t, l, 1000, 0)
		waits := submit(t, l, 2000, 0)
		want(t, l, goesOn, job.Running)
		end()
		at := time.Now().Add(-time.Second)
		f.set(ends, runner.Status{Phase: runner.Ended, ExitCode: 5, Ended: at})
		f.set(gone, runner.Status{})

		l, end = lead(t, s, f)
		defer end()
		want(t, l, goesOn, job.Running)
		if j := want(t, l, ends, job.Failed); j.ExitCode != 5 || !j.Ended.Equal(at.Truncate(time.Millisecond)) {
			t.Errorf("got %+v", j)
		}
		want(t, l, gone, job.Lost)
		want(t, l, waits, job.Running)
		for id, n := range f.starts {
			if n != 1 {
				t.Errorf("job %s started %d times", id, n)
			}
		}
	})
}

func TestUnavailable(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		f.mu.Lock()
		f.down = true
		f.mu.Unlock()
		id := submit(t, l, 1000, 0)
		want(t, l, id, job.Starting)
		f.mu.Lock()
		f.down = false
		f.mu.Unlock()
		want(t, l, id, job.Running)
	})
}

// What is left of a job goes away, even if Docker or the leader does first.
func TestClean(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		id := submit(t, l, 1, 0)
		want(t, l, id, job.Running)
		l.mu.Lock()
		e := l.active[id]
		l.mu.Unlock()
		f.mu.Lock()
		f.down = true
		f.mu.Unlock()
		l.jobs.Go(func() { l.end(e, runner.Status{Phase: runner.Ended}) })
		want(t, l, id, job.Succeeded)
		end()
		if len(f.jobs) != 1 {
			t.Error("it is gone already")
		}

		f.down = false
		l, end = lead(t, s, f)
		defer end()
		want(t, l, id, job.Succeeded)
		if left, err := s.Remaining(t.Context()); err != nil || len(left) != 0 || len(f.jobs) != 0 {
			t.Errorf("%+v is left, %v", left, err)
		}
	})
}

// Docker may start after borgy, for a job that waited or a new one.
func TestDockerLater(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		docker := func(why string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.info.NoDocker = why
		}
		image := job.Spec{Image: "i", CPU: 3000}
		l, end := lead(t, s, f)
		first := submit(t, l, 4000, 0)
		waits, err := l.submit(t.Context(), image)
		if err != nil {
			t.Fatal(err)
		}
		want(t, l, first, job.Running)
		end()
		docker("docker sleeps")
		l, end = lead(t, s, f)
		defer end()
		if _, err := l.submit(t.Context(), image); err == nil || !strings.Contains(err.Error(), "could ever run it: docker sleeps") {
			t.Errorf("got %v", err)
		}
		f.set(first, runner.Status{Phase: runner.Ended})
		want(t, l, waits.ID, job.Queued)
		docker("")
		time.Sleep(10 * time.Second)
		want(t, l, waits.ID, job.Running)
		if _, err := l.submit(t.Context(), image); err != nil {
			t.Error(err)
		}
	})
}

func TestNoStart(t *testing.T) {
	for _, f := range []*fake{{start: errors.New("why")}, {crash: true}} {
		check(t, func(t *testing.T, s *store.Store, empty *fake) {
			f.jobs, f.starts, f.info = empty.jobs, empty.starts, empty.info
			l, end := lead(t, s, f)
			defer end()
			id := submit(t, l, 1000, 0)
			if j := want(t, l, id, job.Failed); j.Error == "" || f.starts[id] != 1 {
				t.Errorf("got %+v after %d starts", j, f.starts[id])
			}
		})
	}
}
