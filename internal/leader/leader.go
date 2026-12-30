// Package leader keeps a cluster's state, and decides when its jobs run.
package leader

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/store"
)

// cleanTime is how long to wait to remove what is left of a job.
const cleanTime = 10 * time.Second

// Files of a cluster's directory.
const (
	database = "borgy.db"
	JobsDir  = "jobs"
)

// Runner is what a leader runs jobs with, on its machine.
type Runner interface {
	runner.Runner
	Info(context.Context) (runner.Info, error)
}

// Leader is the leader of a cluster.
type Leader struct {
	store  *store.Store
	dirs   runner.Dirs
	runner Runner
	ctx    context.Context
	// jobs are what goes on until ctx ends.
	jobs sync.WaitGroup
	// How long to wait before asking again what didn't answer.
	retry time.Duration

	mu sync.Mutex
	// info is what the machine has, and freeCPU and freeMem what its jobs leave.
	info             runner.Info
	freeCPU, freeMem int64
	// active are the jobs that haven't ended, by ID.
	active map[string]*entry
	// queue are those that wait, the oldest first.
	queue []*entry
}

// entry is a job that hasn't ended.
type entry struct {
	job job.Job // under Leader.mu
	// stop is closed when someone asks to stop the job, and done when it ended.
	stop, done chan struct{}
}

func newEntry(j job.Job) *entry {
	e := &entry{job: j, stop: make(chan struct{}), done: make(chan struct{})}
	if j.Stop {
		close(e.stop)
	}
	return e
}

// Run is the leader of the cluster in the directory home until ctx ends: its jobs go on.
func Run(ctx context.Context, home, socket string, local *runner.Local) error {
	s, err := store.Open(filepath.Join(home, database))
	if err != nil {
		return err
	}
	defer s.Close()
	local.Docker.Cluster = s.Cluster
	l := &Leader{store: s, dirs: local.Command.Dirs, runner: local, retry: 2 * time.Second}
	ctx, cancel := context.WithCancel(ctx)
	defer l.jobs.Wait()
	defer cancel()
	if err := l.start(ctx); err != nil {
		return err
	}
	ln, err := api.ListenUnix(socket)
	if err != nil {
		return err
	}
	slog.Info("listening", "socket", socket)
	return api.Serve(ctx, ln, &http.Server{Handler: l.handler()})
}

// start goes on with the jobs that a leader before this one had.
func (l *Leader) start(ctx context.Context) error {
	info, err := l.runner.Info(ctx)
	if err != nil {
		return err
	}
	jobs, err := l.store.Active(ctx)
	if err != nil {
		return err
	}
	remaining, err := l.store.Remaining(ctx)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ctx, l.active = ctx, map[string]*entry{}
	l.info, l.freeCPU, l.freeMem = info, info.CPU, info.Mem
	for _, j := range jobs {
		e := newEntry(j)
		l.active[j.ID] = e
		if j.State == job.Queued {
			l.queue = append(l.queue, e)
			continue
		}
		slog.Info("found again", "job", j.ID, "state", j.State)
		l.launch(e)
	}
	for _, j := range remaining {
		l.jobs.Go(func() { l.clean(j) })
	}
	l.schedule()
	l.jobs.Go(l.lookAgain)
	return nil
}

// lookAgain looks at what the machine has, as long as a job waits that it couldn't run: Docker may start after borgy, such as with the machine.
func (l *Leader) lookAgain() {
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
		l.mu.Lock()
		waits := slices.ContainsFunc(l.queue, func(e *entry) bool { return l.refuses(&e.job.Spec) != "" })
		l.mu.Unlock()
		if !waits {
			continue
		}
		l.refresh(l.ctx)
		l.mu.Lock()
		l.schedule()
		l.mu.Unlock()
	}
}

// refuses says why the machine could never run a job, or nothing if it could. l.mu is locked.
func (l *Leader) refuses(s *job.Spec) string {
	switch {
	case s.CPU > l.info.CPU:
		return fmt.Sprintf("it needs %s CPUs, and this one has %s", cpus(s.CPU), cpus(l.info.CPU))
	case s.Mem > l.info.Mem:
		return fmt.Sprintf("it needs %d MiB of memory, and this one has %d", s.Mem>>20, l.info.Mem>>20)
	case s.Image != "":
		return l.info.NoDocker
	}
	return ""
}

// place says why no machine could ever run a job, if so.
func (l *Leader) place(ctx context.Context, s *job.Spec) error {
	why := func() string {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.refuses(s)
	}
	if why() == "" {
		return nil
	}
	// Docker may have started since.
	l.refresh(ctx)
	if why := why(); why != "" {
		return api.Refuse(fmt.Errorf("no machine could ever run it: %s", why))
	}
	return nil
}

// refresh looks at what the machine has.
func (l *Leader) refresh(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	info, err := l.runner.Info(ctx)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.freeCPU += info.CPU - l.info.CPU
	l.freeMem += info.Mem - l.info.Mem
	l.info = info
}

// submit adds a job, which starts now if it can.
func (l *Leader) submit(ctx context.Context, spec job.Spec) (job.Job, error) {
	if err := spec.Check(); err != nil {
		return job.Job{}, api.Refuse(err)
	}
	if err := l.place(ctx, &spec); err != nil {
		return job.Job{}, err
	}
	j := job.Job{ID: job.NewID(), Account: job.Local, Owner: job.Local, Spec: spec, State: job.Queued, Created: time.Now()}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.store.Add(ctx, j); err != nil {
		return job.Job{}, err
	}
	e := newEntry(j)
	l.active[j.ID] = e
	l.queue = append(l.queue, e)
	l.schedule()
	return e.job, nil
}

func cpus(n int64) string { return strconv.FormatFloat(float64(n)/1000, 'f', -1, 64) }

// schedule starts the jobs that fit, the oldest first: a smaller one may go before a larger one that waits.
// l.mu is locked.
func (l *Leader) schedule() {
	l.queue = slices.DeleteFunc(l.queue, func(e *entry) bool {
		if e.job.Stop {
			l.finish(e, runner.Status{})
			return true
		}
		s := &e.job.Spec
		if s.CPU > l.freeCPU || s.Mem > l.freeMem || l.refuses(s) != "" {
			return false
		}
		e.job.State = job.Starting
		l.save(e.job)
		l.launch(e)
		return true
	})
}

// launch follows a job until it ends. l.mu is locked.
func (l *Leader) launch(e *entry) {
	l.freeCPU -= e.job.Spec.CPU
	l.freeMem -= e.job.Spec.Mem
	l.jobs.Go(func() { l.follow(e) })
}

// save writes a job, and only logs an error: what runs the job knows what became of it, and the next leader asks. l.mu is locked.
func (l *Leader) save(j job.Job) {
	if err := l.store.Update(context.WithoutCancel(l.ctx), j); err != nil {
		slog.Error("write a job", "job", j.ID, "error", err)
	}
}

// follow brings a job to its end, from wherever it is at: a new job, or one that another leader started.
func (l *Leader) follow(e *entry) {
	l.mu.Lock()
	j := e.job
	l.mu.Unlock()
	r := l.runner
	log := slog.With("job", j.ID)

	// Until someone asks to stop the job.
	unstopped, cancel := context.WithCancel(l.ctx)
	defer cancel()
	go func() {
		select {
		case <-e.stop:
			cancel()
		case <-unstopped.Done():
		}
	}()

	asked := false   // the job to stop
	started := false // by this leader
	problem := ""    // the last one
	for l.ctx.Err() == nil {
		s, err := r.Status(l.ctx, j)
		stop := false
		select {
		case <-e.stop:
			stop = true
			cancel()
		default:
		}
		switch {
		case err != nil:
		case s.Phase == runner.Ended:
			err = r.Collect(l.ctx, j)
			if l.ctx.Err() != nil || errors.Is(err, runner.ErrUnavailable) {
				break
			}
			if err != nil {
				log.Warn("some of the output may be missing", "error", err)
			}
			l.end(e, s)
			return
		case s.Phase == runner.Lost, s.Phase == runner.Missing && j.State == job.Running:
			l.end(e, runner.Status{Phase: runner.Lost, Error: "nobody saw its end: did the machine restart?"})
			return
		case s.Phase == runner.Missing && stop:
			l.end(e, runner.Status{})
			return
		case s.Phase == runner.Missing && started:
			l.end(e, runner.Status{ExitCode: 1, Error: "it didn't start"})
			return
		case s.Phase == runner.Missing:
			err = r.Start(unstopped, j)
			if err != nil && unstopped.Err() == nil && !errors.Is(err, runner.ErrUnavailable) {
				l.end(e, runner.Status{ExitCode: 1, Error: err.Error()})
				return
			}
			started = err == nil
			if unstopped.Err() != nil {
				err = nil
			}
		default:
			if j.State != job.Running {
				j = l.running(e, s)
			}
			switch {
			case stop && !asked:
				err = r.Stop(l.ctx, j)
				asked = err == nil
			case stop:
				err = r.Wait(l.ctx, j)
			default:
				if err = r.Wait(unstopped, j); unstopped.Err() != nil {
					err = nil
				}
			}
		}
		if err != nil && l.ctx.Err() == nil {
			// Docker may be away for long.
			if err.Error() != problem {
				log.Warn("try again until it works", "error", err)
			}
			problem = err.Error()
			select {
			case <-l.ctx.Done():
			case <-time.After(l.retry):
			}
		}
	}
}

func (l *Leader) running(e *entry, s runner.Status) job.Job {
	l.mu.Lock()
	defer l.mu.Unlock()
	e.job.State, e.job.Started = job.Running, dateOr(s.Started, time.Now())
	l.save(e.job)
	return e.job
}

func dateOr(t, other time.Time) time.Time {
	if t.IsZero() {
		return other
	}
	return t
}

// end ends a job, gives what it had to others, and leaves nothing of it.
func (l *Leader) end(e *entry, s runner.Status) {
	l.mu.Lock()
	e.job.Remains = true
	l.finish(e, s)
	ended := e.job
	l.freeCPU += ended.Spec.CPU
	l.freeMem += ended.Spec.Mem
	l.schedule()
	l.mu.Unlock()
	l.clean(ended)
}

// clean removes what is left of a job that ended, once Docker is there if it needs it.
// If this leader ends before, the next one does it.
func (l *Leader) clean(j job.Job) {
	for {
		// It takes little time, so a leader that ends still does it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(l.ctx), cleanTime)
		err := l.runner.Remove(ctx, j)
		cancel()
		if !errors.Is(err, runner.ErrUnavailable) && !errors.Is(err, context.DeadlineExceeded) {
			if err != nil {
				slog.Warn("remove what is left of a job", "job", j.ID, "error", err)
			}
			l.mu.Lock()
			j.Remains = false
			l.save(j)
			l.mu.Unlock()
			return
		}
		select {
		case <-l.ctx.Done():
			return
		case <-time.After(l.retry):
		}
	}
}

// finish writes how a job ended. l.mu is locked.
func (l *Leader) finish(e *entry, s runner.Status) {
	j := &e.job
	j.ExitCode, j.Error = s.ExitCode, s.Error
	j.Started, j.Ended = dateOr(s.Started, j.Started), dateOr(s.Ended, time.Now())
	switch {
	case j.Stop:
		j.State = job.Stopped
	case s.Phase == runner.Lost:
		j.State = job.Lost
	case s.ExitCode == 0 && s.Error == "":
		j.State = job.Succeeded
	default:
		j.State = job.Failed
	}
	l.save(*j)
	delete(l.active, j.ID)
	close(e.done)
	slog.Info("ended", "job", j.ID, "state", j.State, "exit", j.ExitCode)
}

// find returns a job, and its entry if it hasn't ended.
func (l *Leader) find(ctx context.Context, id string) (job.Job, *entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	j, err := l.store.Get(ctx, id)
	if err != nil {
		return j, nil, err
	}
	if e := l.active[j.ID]; e != nil {
		return e.job, e, nil
	}
	return j, nil, nil
}

// stop stops a job, and returns once it ended.
func (l *Leader) stop(ctx context.Context, id string) (job.Job, error) {
	j, e, err := l.find(ctx, id)
	if err != nil || e == nil {
		return j, err
	}
	l.mu.Lock()
	l.askStop(e)
	l.mu.Unlock()
	return l.wait(ctx, e)
}

// askStop asks a job to stop, if nobody did. l.mu is locked.
func (l *Leader) askStop(e *entry) {
	if !e.job.Stop && !e.job.State.Ended() {
		e.job.Stop = true
		l.save(e.job)
		close(e.stop)
		l.schedule()
	}
}

func (l *Leader) wait(ctx context.Context, e *entry) (job.Job, error) {
	select {
	case <-ctx.Done():
		return job.Job{}, ctx.Err()
	case <-e.done:
		l.mu.Lock()
		defer l.mu.Unlock()
		return e.job, nil
	}
}

// list returns the jobs that haven't ended, or all of them, that have the labels, the oldest first.
func (l *Leader) list(ctx context.Context, all bool, labels []string) ([]job.Job, error) {
	list := l.store.Active
	if all {
		list = l.store.All
	}
	jobs, err := list(ctx)
	return slices.DeleteFunc(jobs, func(j job.Job) bool { return !j.Spec.Has(labels) }), err
}
