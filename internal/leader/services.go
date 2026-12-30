package leader

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/stream"
)

const (
	// A service whose job ends gets another after minDelay, then twice as long each time, up to maxDelay, until one runs for steady.
	minDelay = time.Second
	maxDelay = time.Minute
	steady   = time.Minute
	// moveAfter is how long a service that can move waits for its machine: a restart isn't worth a move.
	moveAfter = 2 * time.Minute
	// again is how long to wait before trying what may work later.
	again = 10 * time.Second
	// keptJobs is how many jobs of a service that ended are kept, with their output.
	keptJobs = 5
)

// service is a service, under Leader.mu.
type service struct {
	job.Service
	// current is its job, until it ended, and last the one before, if any.
	current *entry
	last    *job.Job
	// home is the machine where it last ran, and tried those where it couldn't start since, the last one last.
	home  string
	tried []string
	// failures counts the jobs that ended too soon in a row, and next is when another may start.
	failures int
	next     time.Time
	// fronts are the ports that lead to it, by address.
	fronts map[string]*front
	// problem is why some don't.
	problem string
	removed bool
	// held is its last job, whose share of the machine is still its own until the next takes it.
	held *entry
	// wake has keep look again.
	wake chan struct{}
}

func newService(s job.Service) *service {
	return &service{Service: s, fronts: map[string]*front{}, wake: make(chan struct{}, 1)}
}

func (s *service) look() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// adopt finds the job that a service has already, if any: the newest. l.mu is locked.
func (l *Leader) adopt(s *service) {
	for _, e := range l.active {
		// Another took its place already, and it only has yet to stop.
		if e.job.Stop && s.last != nil && s.last.Created.After(e.job.Created) {
			continue
		}
		if e.job.Service == s.Spec.Name && (s.current == nil || e.job.Created.After(s.current.job.Created)) {
			s.current = e
		}
	}
}

// keep keeps a service as it should be, until it is removed, or l.ctx ends.
func (l *Leader) keep(s *service) {
	for l.ctx.Err() == nil {
		l.mu.Lock()
		wait := l.step(s)
		var done <-chan struct{}
		if s.current != nil {
			done = s.current.done
		} else if s.removed {
			l.mu.Unlock()
			return
		}
		l.mu.Unlock()
		var timer <-chan time.Time
		if wait > 0 {
			timer = time.After(wait)
		}
		select {
		case <-l.ctx.Done():
		case <-s.wake:
		case <-done:
		case <-timer:
		}
	}
}

// step brings a service closer to what it should be, and returns when to look again, or 0 if only an event calls for it. l.mu is locked.
func (l *Leader) step(s *service) (wait time.Duration) {
	now := time.Now()
	if s.problem = ""; !s.Stopped {
		if err := l.openFronts(s); err != nil {
			s.problem, wait = err.Error(), again
		}
	}
	s.closeFronts()

	if s.current != nil && s.current.job.State.Ended() {
		s.ended(s.current.job, now)
		s.current = nil
	}
	if e := s.current; e != nil {
		if s.Stopped || !s.Wants(&e.job) {
			l.askStop(e)
		}
		if e.machine == nil {
			after := l.awaits(s)
			if after == 0 {
				l.schedule()
			}
			return sooner(wait, after)
		}
		move, after := l.moves(s, now)
		if !move {
			return sooner(wait, after)
		}
		// Its job stops once its machine is back.
		slog.Warn("a service moves, as its machine is offline", "service", s.Spec.Name, "machine", e.job.Machine)
		l.askStop(e)
		close(e.left)
		// The service may be removed, and another by its name find the job again.
		e.left = make(chan struct{})
		s.current, s.failures, s.next = nil, 0, now
	}
	if s.Stopped {
		s.release()
		l.schedule()
		return 0
	}
	if left := s.next.Sub(now); left > 0 {
		return sooner(wait, left)
	}
	e, err := l.enqueue(l.ctx, s.Next(), s.Spec.Name)
	if err != nil {
		if l.ctx.Err() == nil {
			slog.Error("start a service", "service", s.Spec.Name, "error", err)
		}
		return again
	}
	s.current = e
	s.release()
	l.schedule()
	l.pruneJobs(s)
	return sooner(wait, l.awaits(s))
}

func sooner(a, b time.Duration) time.Duration {
	if a == 0 || b == 0 {
		return max(a, b)
	}
	return min(a, b)
}

// holds says if a service is to keep what its job e had, which ended, for the next: others could have it for long. l.mu is locked.
func (l *Leader) holds(s *service, e *entry) bool {
	if s == nil || s.current != e || s.Stopped || e.machine.removed {
		return false
	}
	next := s.Next()
	return next.Machine == "" || next.Machine == e.machine.Name
}

// on says if a service is on a machine, even between two of its jobs. l.mu is locked.
func (s *service) on(m *machine) bool {
	return !s.Stopped && (s.Next().Machine == m.Name || s.held != nil && s.held.machine == m)
}

// release gives what the service holds to others. l.mu is locked.
func (s *service) release() {
	if s.held != nil {
		s.held.machine.take(&s.held.job, false)
		s.held = nil
	}
}

// ran takes note of where a job ran, or couldn't start.
func (s *service) ran(j *job.Job) {
	switch {
	case j.Machine == "":
	case !j.Started.IsZero():
		s.home, s.tried = j.Machine, nil
	case j.State.Ended() && !j.Stop:
		s.tried = append(slices.DeleteFunc(s.tried, func(name string) bool { return name == j.Machine }), j.Machine)
	}
}

// choices are the machines for a service's next job, the best first: it only moves if it has to, but if it can't start somewhere, it tries all the others.
// l.mu is locked.
func (l *Leader) choices(s *service) []*machine {
	rank := func(m *machine) int {
		if i := slices.Index(s.tried, m.Name); i >= 0 {
			return 2 + i
		} else if m.Name == s.home {
			return 0
		}
		return 1
	}
	return slices.SortedStableFunc(slices.Values(l.machines), func(a, b *machine) int { return rank(a) - rank(b) })
}

// awaits returns how long a service that may move, and is between two jobs, still waits for its machine, which went offline. l.mu is locked.
func (l *Leader) awaits(s *service) time.Duration {
	m := l.named(s.home)
	if !s.Spec.Move || m == nil || m.runner != nil || m.Paused || slices.Contains(s.tried, m.Name) || !m.may(&s.Spec.Job) {
		return 0
	}
	return max(moveAfter-time.Since(m.since), 0)
}

// ended decides when the job after j starts.
func (s *service) ended(j job.Job, now time.Time) {
	s.ran(&j)
	s.last, s.next = &j, now
	if j.Stop {
		s.failures = 0
		return
	}
	if !j.Started.IsZero() && j.Ended.Sub(j.Started) >= steady {
		s.failures = 0
	}
	s.next = now.Add(min(minDelay<<min(s.failures, 10), maxDelay))
	s.failures++
}

// moves says if a service is to go to another machine now, or else when to look again. l.mu is locked.
func (l *Leader) moves(s *service, now time.Time) (bool, time.Duration) {
	m := s.current.machine
	if s.Stopped || m == nil || m.removed || m.runner != nil {
		return false, 0
	}
	if on := s.Spec.Job.Machine; on != "" && on != m.Name {
		// Someone sent it elsewhere.
		return true, 0
	}
	// One that was left behind there holds nothing back either.
	left := s.current.job.Stop && s.Machine != m.Name
	if !s.Spec.Move && !left {
		return false, 0
	}
	if wait := moveAfter - now.Sub(m.since); wait > 0 {
		return false, wait
	}
	next := s.Next()
	// It may have to wait there, but before the jobs that do.
	return slices.ContainsFunc(l.machines, func(o *machine) bool {
		return o != m && o.runner != nil && (next.Machine == "" || next.Machine == o.Name) && o.refuses(&next) == ""
	}), again
}

// pruneJobs forgets all but the last jobs of a service, which may start many. l.mu is locked.
func (l *Leader) pruneJobs(s *service) {
	jobs, err := l.store.ServiceJobs(l.ctx, s.Spec.Name)
	kept := 0
	for _, j := range jobs {
		if !j.State.Ended() || j.Remains {
			continue
		}
		if kept++; kept > keptJobs {
			err = errors.Join(err, l.dirs.Clear(j), l.store.Delete(l.ctx, j.ID))
		}
	}
	if err != nil && l.ctx.Err() == nil {
		slog.Warn("forget the old jobs of a service", "service", s.Spec.Name, "error", err)
	}
}

// machineAway has the services that can move look for another machine, soon. l.mu is locked.
func (l *Leader) machineAway() {
	for _, s := range l.services {
		s.look()
	}
}

// front is a port of this machine that leads to a service.
type front struct {
	ln net.Listener
	// close ends its connections too, and again listens after ln is closed.
	close func()
	again func() error
}

// listenAt is where a port is published.
func listenAt(p job.Publish) string { return net.JoinHostPort(p.Address, strconv.Itoa(p.Port)) }

// openFronts listens where the service is published, if it doesn't yet. l.mu is locked.
func (l *Leader) openFronts(s *service) error {
	var errs []error
	for _, p := range s.Spec.Publish {
		at := listenAt(p)
		if s.fronts[at] != nil {
			continue
		}
		f := &front{}
		ctx, cancel := context.WithCancel(l.ctx)
		if err := l.listenFront(ctx, s, at, f); err != nil {
			cancel()
			errs = append(errs, fmt.Errorf("can't publish it: %w", err))
			continue
		}
		// It is closed now, for another to listen there.
		f.close = func() { cancel(); f.ln.Close() }
		f.again = func() error { return l.listenFront(ctx, s, at, f) }
		s.fronts[at] = f
	}
	return errors.Join(errs...)
}

// listenFront listens at a port, until ctx or the listener ends.
func (l *Leader) listenFront(ctx context.Context, s *service, at string, f *front) error {
	ln, err := listen(at)
	if err != nil {
		return err
	}
	f.ln = ln
	context.AfterFunc(ctx, func() { ln.Close() })
	l.jobs.Go(func() {
		for {
			conn, err := ln.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			} else if err != nil {
				// Such as too many open files.
				select {
				case <-ctx.Done():
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}
			l.jobs.Go(func() { l.toService(ctx, s, at, conn.(*net.TCPConn)) })
		}
	})
	return nil
}

func (s *service) publishes(at string) bool {
	return slices.ContainsFunc(s.Spec.Publish, func(p job.Publish) bool { return listenAt(p) == at })
}

// closeFronts closes those where the service isn't published anymore. l.mu is locked.
func (s *service) closeFronts() {
	for at, f := range s.fronts {
		if s.Stopped || !s.publishes(at) {
			f.close()
			delete(s.fronts, at)
		}
	}
}

// toService has a connection to a service go to its job.
func (l *Leader) toService(ctx context.Context, s *service, at string, conn *net.TCPConn) {
	l.mu.Lock()
	e, to := s.current, 0
	for _, p := range s.Spec.Publish {
		if listenAt(p) == at {
			to = p.To
		}
	}
	if e == nil || e.job.State != job.Running || to == 0 {
		l.mu.Unlock()
		conn.Close()
		return
	}
	j, m := e.job, e.machine
	if l.loops(&j.Spec, m, to) {
		l.mu.Unlock()
		slog.Warn("a service is to listen on a port where borgy does", "service", s.Spec.Name, "port", to)
		conn.Close()
		return
	}
	l.mu.Unlock()
	there, err := l.runnerOf(m).Dial(ctx, j, to)
	if err != nil {
		conn.Close()
		if ctx.Err() == nil {
			slog.Warn("connect to a service", "service", s.Spec.Name, "port", to, "error", err)
		}
		return
	}
	stream.Splice(ctx, conn, there)
}

// loops says if a job's port is one where the leader listens for a service: to connect to it would come back here. l.mu is locked.
func (l *Leader) loops(s *job.Spec, m *machine, port int) bool {
	if s.Image != "" || m != l.machines[0] {
		return false
	}
	for _, other := range l.services {
		for at := range other.fronts {
			if host, p, err := net.SplitHostPort(at); err == nil && p == strconv.Itoa(port) && local(host) {
				return true
			}
		}
	}
	return false
}

// local says if who listens on host gets what goes to localhost.
func local(host string) bool {
	ip := net.ParseIP(host)
	return host == "" || ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

func (l *Leader) serviceNamed(name string) (*service, error) {
	if s := l.services[name]; s != nil {
		return s, nil
	}
	return nil, api.Error{Status: http.StatusNotFound, Message: fmt.Sprintf("there is no service %s", printable(name))}
}

// runService has a service be as spec says, whether there is one of that name or not: a job that wouldn't change goes on.
func (l *Leader) runService(ctx context.Context, spec job.ServiceSpec) (api.Service, error) {
	if err := spec.Check(); err != nil {
		return api.Service{}, api.Refuse(err)
	}
	if !spec.Move {
		l.setMachine(&spec.Job)
	}
	names, err := l.place(ctx, &spec.Job)
	if err != nil {
		return api.Service{}, err
	}
	for _, p := range spec.Publish {
		if spec.Job.Image == "" && slices.Contains(names, l.name()) && p.Port == p.To && local(p.Address) {
			return api.Service{}, api.Refuse(fmt.Errorf("borgy and the service can't both listen on port %d of the leader's machine: publish it as another, such as %d:%d", p.To, p.To+1, p.To))
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	old := l.services[spec.Name]
	s := old
	if old == nil {
		s = newService(job.Service{Account: job.Local, Owner: job.Local, Created: time.Now()})
	}
	before := s.Service
	s.Spec, s.Stopped = spec, false
	if m := l.named(s.Machine); spec.Move || m == nil || !m.may(&spec.Job) {
		s.Machine = ""
		if e := s.current; !spec.Move && e != nil && e.job.State == job.Running && !e.job.Stop && slices.Contains(names, e.job.Machine) {
			s.Machine = e.job.Machine
		}
	}
	if e := s.current; e != nil && !s.Wants(&e.job) {
		if err := l.stuck(s); err != nil {
			s.Service = before
			return api.Service{}, err
		}
	}
	// Those that it leaves may be in the way of the others, on another address: their connections end once all is well.
	aside := map[string]*front{}
	for at, f := range s.fronts {
		if !s.publishes(at) && slices.ContainsFunc(spec.Publish, func(p job.Publish) bool { return strconv.Itoa(p.Port) == portOf(at) }) {
			f.ln.Close()
			aside[at] = f
		}
	}
	err = l.openFronts(s)
	if err != nil {
		err = api.Refuse(err)
	} else {
		err = l.store.SaveService(ctx, s.Service)
	}
	if err != nil {
		s.Service = before
		s.Stopped = s.Stopped || old == nil
		s.closeFronts()
		for at, f := range aside {
			if s.fronts[at] == f && f.again() != nil {
				// Someone took it: step tries again.
				f.close()
				delete(s.fronts, at)
			}
		}
		s.look()
		return api.Service{}, err
	}
	if old == nil {
		l.services[spec.Name] = s
		l.adopt(s)
		l.jobs.Go(func() { l.keep(s) })
	}
	// What couldn't start before may now.
	s.failures, s.next, s.tried = 0, time.Now(), nil
	l.step(s)
	s.look()
	return l.describeService(s), nil
}

// stuck says why a service that has a job couldn't have another, if that could only be on a machine that gets none for now. l.mu is locked.
func (l *Leader) stuck(s *service) error {
	if s.current == nil || s.current.machine == nil {
		return nil
	}
	next, paused := s.Next(), ""
	for _, m := range l.machines {
		if !m.may(&next) {
			continue
		}
		if !m.Paused {
			return nil
		}
		paused = cmp.Or(paused, m.Name)
	}
	if paused == "" {
		return nil
	}
	return api.Refuse(fmt.Errorf("%s would only stop: %s takes no jobs until borgy machine resume %[2]s", s.Spec.Name, paused))
}

// changeService calls change on a service, which returns the job to wait for, if any, then returns the service.
func (l *Leader) changeService(ctx context.Context, name string, change func(*service) (*entry, error)) (api.Service, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, err := l.serviceNamed(name)
	if err != nil {
		return api.Service{}, err
	}
	e, err := change(s)
	if err != nil {
		return api.Service{}, err
	}
	var left chan struct{}
	if e != nil {
		left = e.left
	}
	l.step(s)
	s.look()
	if e != nil {
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-e.done:
		case <-left:
		}
		l.mu.Lock()
		if err == nil {
			l.step(s)
		}
	}
	return l.describeService(s), err
}

// setStopped changes whether a service is stopped, unless it can't be written. l.mu is locked.
func (l *Leader) setStopped(ctx context.Context, s *service, stopped bool) error {
	changed := s.Service
	changed.Stopped = stopped
	if err := l.store.SaveService(ctx, changed); err != nil {
		return err
	}
	s.Service = changed
	return nil
}

func (l *Leader) startService(ctx context.Context, name string) (api.Service, error) {
	return l.changeService(ctx, name, func(s *service) (*entry, error) {
		if err := l.setStopped(ctx, s, false); err != nil {
			return nil, err
		}
		s.failures, s.next = 0, time.Now()
		return nil, nil
	})
}

// stopService stops a service until someone starts it, and returns once its job ended.
func (l *Leader) stopService(ctx context.Context, name string) (api.Service, error) {
	return l.changeService(ctx, name, func(s *service) (*entry, error) {
		return s.current, l.setStopped(ctx, s, true)
	})
}

// restartService has another job take the place of a service's.
func (l *Leader) restartService(ctx context.Context, name string) (api.Service, error) {
	return l.changeService(ctx, name, func(s *service) (*entry, error) {
		if s.Stopped {
			return nil, api.Refuse(fmt.Errorf("%s is stopped: start it", name))
		}
		if err := l.stuck(s); err != nil {
			return nil, err
		}
		s.failures, s.next = 0, time.Now()
		if s.current != nil {
			l.askStop(s.current)
		}
		return s.current, nil
	})
}

// removeService stops a service and forgets it, and returns once its job ended.
func (l *Leader) removeService(ctx context.Context, name string) (api.Service, error) {
	return l.changeService(ctx, name, func(s *service) (*entry, error) {
		if err := l.store.RemoveService(ctx, name); err != nil {
			return nil, err
		}
		s.Stopped, s.removed = true, true
		delete(l.services, name)
		return s.current, nil
	})
}

func (l *Leader) listServices() []api.Service {
	l.mu.Lock()
	defer l.mu.Unlock()
	list := []api.Service{}
	for _, s := range l.services {
		list = append(list, l.describeService(s))
	}
	slices.SortFunc(list, func(a, b api.Service) int { return cmp.Compare(a.Service.Spec.Name, b.Service.Spec.Name) })
	return list
}

func (l *Leader) getService(name string) (api.Service, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, err := l.serviceNamed(name)
	if err != nil {
		return api.Service{}, err
	}
	return l.describeService(s), nil
}

// describeService is a service as others see it. l.mu is locked.
func (l *Leader) describeService(s *service) api.Service {
	d := api.Service{Service: s.Service, Problem: s.problem, Job: s.last}
	e := s.current
	if e != nil {
		j := e.job
		d.Job = &j
	}
	switch {
	case e != nil && e.job.State == job.Queued:
		d.State = string(job.Queued)
		if _, err := l.placesNow(&e.job.Spec, false); err != nil {
			d.Problem = cmp.Or(d.Problem, err.Error())
		} else if m := l.named(e.job.Spec.Machine); m != nil && m.runner == nil {
			d.Problem = cmp.Or(d.Problem, m.Name+" is offline")
		}
	case e != nil && !e.job.State.Ended():
		d.State = string(e.job.State)
		if e.job.Stop {
			d.State = "stopping"
		}
		if e.machine != nil && e.machine.runner == nil {
			d.State = string(api.Offline)
		}
	case s.Stopped:
		d.State = string(job.Stopped)
	default:
		d.State = "restarting"
	}
	return d
}
