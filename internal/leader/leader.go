// Package leader keeps a cluster's state, and decides when its jobs run.
package leader

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/release"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/store"
	"github.com/lachaloupe/borgy/internal/worker"
)

// cleanTime is how long to wait for a machine to remove what is left of a job.
const cleanTime = 10 * time.Second

// Files of a cluster's directory.
const (
	database = "borgy.db"
	JobsDir  = "jobs"
)

// Leader is the leader of a cluster.
type Leader struct {
	store *store.Store
	dirs  runner.Dirs
	home  string
	// exe is borgy itself, for the machines that join.
	exe string
	// builds are borgy for other systems.
	builds *release.Builds
	ctx    context.Context
	// jobs are what goes on until ctx ends.
	jobs sync.WaitGroup
	// How long to wait before asking again what didn't answer.
	retry time.Duration
	door  door

	mu sync.Mutex
	// machines are in the order that jobs are offered to them, the leader's own first.
	machines []*machine
	// clients are the machines whose commands may come here.
	clients []*clientMachine
	// pending are the machines that ask to join, by key, and invites the invitations, by token.
	pending map[string]*asks
	invites map[string]invite
	// active are the jobs that haven't ended, by ID.
	active map[string]*entry
	// queue are those that wait, the oldest first.
	queue []*entry
	// paused has schedule wait for the whole queue.
	paused bool
	// services are by name.
	services map[string]*service
}

// entry is a job that hasn't ended.
type entry struct {
	job     job.Job  // under Leader.mu
	machine *machine // that runs it, if any does yet, under Leader.mu
	// stop is closed when someone asks to stop the job, and done when it ended.
	stop, done chan struct{}
	// left is closed when its service goes on without it, as its machine is offline.
	left chan struct{}
}

func newEntry(j job.Job) *entry {
	e := &entry{job: j, stop: make(chan struct{}), done: make(chan struct{}), left: make(chan struct{})}
	if j.Stop {
		close(e.stop)
	}
	return e
}

// HasCluster says if the directory home has a cluster of its own.
func HasCluster(home string) (bool, error) {
	_, err := os.Stat(filepath.Join(home, database))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// ReleasesEnv is the variable that has the URL of a mirror of borgy's releases.
const ReleasesEnv = "BORGY_RELEASES"

// Run is the leader of the cluster in the directory home, of a version of borgy, until ctx ends: its jobs go on.
func Run(ctx context.Context, home, socket, version string, local *runner.Local) error {
	s, err := store.Open(filepath.Join(home, database))
	if err != nil {
		return err
	}
	defer s.Close()
	local.Docker.Cluster = s.Cluster
	l := &Leader{store: s, dirs: local.Command.Dirs, home: home, exe: local.Command.Exe, retry: 2 * time.Second}
	l.builds = release.New(filepath.Join(home, buildsDir), version, cmp.Or(os.Getenv(ReleasesEnv), release.URL))
	if runtime.GOOS == "linux" {
		// This version, even if there is another in its place since.
		l.exe = "/proc/self/exe"
	}
	ctx, cancel := context.WithCancel(ctx)
	defer l.jobs.Wait()
	defer cancel()
	if err := l.start(ctx, local); err != nil {
		return err
	}
	l.jobs.Go(l.keepOpen)
	l.jobs.Go(l.keepUpgraded)
	ln, err := api.ListenUnix(socket)
	if err != nil {
		return err
	}
	slog.Info("listening", "socket", socket)
	return api.Serve(ctx, ln, &http.Server{Handler: l.handler()})
}

// start goes on with the jobs that a leader before this one had. local is its own machine.
func (l *Leader) start(ctx context.Context, local worker.Runner) error {
	info, err := local.Info(ctx)
	if err != nil {
		return err
	}
	machines, err := l.store.Machines(ctx)
	if err != nil {
		return err
	}
	clients, err := l.store.Clients(ctx)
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
	services, err := l.store.Services(ctx)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ctx, l.services = ctx, map[string]*service{}
	l.active, l.pending, l.invites = map[string]*entry{}, map[string]*asks{}, map[string]invite{}
	for _, m := range machines {
		l.machines = append(l.machines, &machine{Machine: m, freeCPU: m.Info.CPU, freeMem: m.Info.Mem, since: time.Now()})
	}
	for _, c := range clients {
		l.clients = append(l.clients, newClient(c))
	}
	if len(l.machines) == 0 {
		host, err := os.Hostname()
		if err != nil {
			return err
		}
		if _, err := l.add(ctx, "", "", host, info); err != nil {
			return err
		}
	}
	own := l.machines[0]
	l.update(own, info)
	own.runner = local
	for _, j := range jobs {
		e := newEntry(j)
		l.active[j.ID] = e
		if j.State == job.Queued {
			l.enter(e)
			continue
		}
		slog.Info("found again", "job", j.ID, "state", j.State)
		m := l.named(j.Machine)
		if m == nil {
			m = &machine{removed: true}
		}
		l.launch(e, m)
	}
	for _, j := range remaining {
		m := l.named(j.Machine)
		if m == nil {
			m = &machine{removed: true}
		}
		l.jobs.Go(func() { l.clean(j, m) })
	}
	for _, v := range services {
		s := newService(v)
		last, err := l.store.ServiceJobs(ctx, v.Spec.Name)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(last, func(j job.Job) bool { return j.State.Ended() }); i >= 0 {
			s.last = &last[i]
		}
		if i := slices.IndexFunc(last, func(j job.Job) bool { return !j.Started.IsZero() }); i >= 0 {
			s.ran(&last[i])
		}
		l.adopt(s)
		l.services[v.Spec.Name] = s
	}
	l.paused = true
	for _, s := range l.services {
		// The leader before may have ended between two writes.
		on := s.Machine
		if l.named(on) == nil {
			// It was removed.
			on = ""
		}
		if e := s.current; e != nil && !s.Spec.Move && on == "" && e.job.State == job.Running && l.named(e.job.Machine) != nil && !e.job.Stop {
			on = e.job.Machine
		}
		if on != s.Machine {
			s.Machine = on
			if err := l.store.SaveService(ctx, s.Service); err != nil {
				return err
			}
		}
		l.step(s)
		l.jobs.Go(func() { l.keep(s) })
	}
	for _, e := range l.active {
		if name := e.job.Service; name != "" && l.services[name] == nil {
			// It was removed.
			l.askStop(e)
		}
	}
	l.paused = false
	l.schedule()
	l.jobs.Go(l.lookAgain)
	return nil
}

// lookAgain asks the machines what they have, as long as a job waits that none of those that are online could run: Docker may start after borgy, such as with the machine.
func (l *Leader) lookAgain() {
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-time.After(again):
		}
		l.mu.Lock()
		waits := slices.ContainsFunc(l.queue, func(e *entry) bool { return l.unknown(&e.job.Spec) })
		for _, s := range l.services {
			next := s.Next()
			waits = waits || s.Spec.Move && s.current != nil && s.current.machine != nil && s.current.machine.runner == nil && l.unknown(&next)
		}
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

// unknown says if no machine that is online could run a job, as far as this leader knows, though one may have changed. l.mu is locked.
func (l *Leader) unknown(s *job.Spec) bool {
	some := false
	for _, m := range l.machines {
		if m.runner == nil || s.Machine != "" && s.Machine != m.Name {
			continue
		}
		if m.refuses(s) == "" {
			return false
		}
		some = true
	}
	return some
}

// submit adds a job, which starts now if it can.
func (l *Leader) submit(ctx context.Context, spec job.Spec) (job.Job, error) {
	if err := spec.Check(); err != nil {
		return job.Job{}, api.Refuse(err)
	}
	l.setMachine(&spec)
	if _, err := l.place(ctx, &spec); err != nil {
		return job.Job{}, err
	}
	return l.addJob(ctx, spec)
}

// addJob adds a job that has a place.
func (l *Leader) addJob(ctx context.Context, spec job.Spec) (job.Job, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, err := l.enqueue(ctx, spec, "")
	if err != nil {
		return job.Job{}, err
	}
	l.schedule()
	return e.job, nil
}

// setMachine has a job run on the leader's machine if it doesn't say where it runs, and may only make sense there: a command, or an image with a directory of the machine's.
func (l *Leader) setMachine(s *job.Spec) {
	own := s.Image == "" || slices.ContainsFunc(s.Volumes, func(v job.Volume) bool { return v.Dir != "" })
	if own && s.Machine == "" && len(s.Needs) == 0 {
		s.Machine = l.name()
	}
}

// submitEverywhere adds a job for each machine that could run it: those that are offline, or that have yet to be upgraded, run theirs later.
func (l *Leader) submitEverywhere(ctx context.Context, spec job.Spec) ([]job.Job, error) {
	if err := spec.Check(); err != nil {
		return nil, api.Refuse(err)
	}
	if spec.Machine != "" {
		return nil, api.Refuse(errors.New("a job that runs everywhere can't name a machine"))
	}
	// Those that aren't sure to have what it needs may have it by now.
	l.refresh(ctx)
	l.mu.Lock()
	names, err := l.placesNow(&spec, true)
	l.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var jobs []job.Job
	for _, name := range names {
		spec.Machine = name
		j, err := l.addJob(ctx, spec)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, nil
}

// enqueue adds a job, of a service if any, for schedule to start. l.mu is locked.
func (l *Leader) enqueue(ctx context.Context, spec job.Spec, service string) (*entry, error) {
	j := job.Job{ID: job.NewID(), Service: service, Account: job.Local, Owner: job.Local, Spec: spec, State: job.Queued, Created: time.Now()}
	if err := l.store.Add(ctx, j); err != nil {
		return nil, err
	}
	e := newEntry(j)
	l.active[j.ID] = e
	l.enter(e)
	return e, nil
}

// enter has a job wait: those of services go first, as they are to run all the time. l.mu is locked.
func (l *Leader) enter(e *entry) {
	at := len(l.queue)
	if e.job.Service != "" {
		if s := l.services[e.job.Service]; s != nil && s.held != nil {
			// What the service holds is for this one, before any other.
			at = 0
		} else if i := slices.IndexFunc(l.queue, func(o *entry) bool { return o.job.Service == "" }); i >= 0 {
			at = i
		}
	}
	l.queue = slices.Insert(l.queue, at, e)
}

func cpus(n int64) string { return strconv.FormatFloat(float64(n)/1000, 'f', -1, 64) }

// schedule starts the jobs that fit, the oldest first: a smaller one may go before a larger one that waits.
// l.mu is locked.
func (l *Leader) schedule() {
	if l.paused {
		return
	}
	l.queue = slices.DeleteFunc(l.queue, func(e *entry) bool {
		if e.job.Stop {
			l.finish(e, runner.Status{})
			return true
		}
		s := &e.job.Spec
		machines := l.machines
		if v := l.services[e.job.Service]; v != nil {
			if l.awaits(v) > 0 {
				return false
			}
			machines = l.choices(v)
		}
		for _, m := range machines {
			if !m.fits(s) {
				continue
			}
			e.job.State, e.job.Machine, e.job.Given = job.Starting, m.Name, m.give(s)
			l.save(e.job)
			l.launch(e, m)
			return true
		}
		return false
	})
}

// launch follows a job on its machine until it ends. l.mu is locked.
func (l *Leader) launch(e *entry, m *machine) {
	e.machine = m
	m.take(&e.job, true)
	l.jobs.Go(func() { l.follow(e, m) })
}

// save writes a job, and only logs an error: what runs the job knows what became of it, and the next leader asks. l.mu is locked.
func (l *Leader) save(j job.Job) {
	if err := l.store.Update(context.WithoutCancel(l.ctx), j); err != nil {
		slog.Error("write a job", "job", j.ID, "error", err)
	}
}

// follow brings a job to its end, from wherever it is at: a new job, or one that another leader started.
func (l *Leader) follow(e *entry, m *machine) {
	l.mu.Lock()
	j := e.job
	l.mu.Unlock()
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
		r := l.runnerOf(m)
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
			l.end(e, runner.Status{Phase: runner.Lost, Error: cmp.Or(s.Error, "nobody saw its end: did the machine restart?")})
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
			// A machine may be offline for days.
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
	l.stays(e)
	return e.job
}

// stays has a service stay on the machine that it first ran on, unless it may move. l.mu is locked.
func (l *Leader) stays(e *entry) {
	s := l.services[e.job.Service]
	if s == nil || s.current != e {
		return
	}
	s.ran(&e.job)
	if s.Spec.Move || s.Machine == e.job.Machine || e.job.Started.IsZero() || e.job.Stop {
		return
	}
	s.Machine = e.job.Machine
	if err := l.store.SaveService(context.WithoutCancel(l.ctx), s.Service); err != nil {
		slog.Error("write a service", "service", e.job.Service, "error", err)
	}
}

func dateOr(t, other time.Time) time.Time {
	if t.IsZero() {
		return other
	}
	return t
}

// end ends a job, gives what it had to others, and leaves nothing of it on its machine.
func (l *Leader) end(e *entry, s runner.Status) {
	l.mu.Lock()
	e.job.Remains = true
	l.finish(e, s)
	ended, m := e.job, e.machine
	if !m.removed {
		// It may have ended before anyone saw it run.
		l.stays(e)
	}
	if s := l.services[ended.Service]; l.holds(s, e) {
		s.held = e
		s.look()
	} else {
		m.take(&ended, false)
	}
	l.schedule()
	l.mu.Unlock()
	l.clean(ended, m)
}

// clean removes what is left of a job that ended, once its machine is there.
// If this leader ends before, the next one does it.
func (l *Leader) clean(j job.Job, m *machine) {
	for {
		// It takes little time, so a leader that ends still does it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(l.ctx), cleanTime)
		err := l.runnerOf(m).Remove(ctx, j)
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
