package leader

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/store"
	"github.com/lachaloupe/borgy/internal/stream"
)

// status is that of an error that doesn't say.
func status(err error) int {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, store.ErrAmbiguous):
		return http.StatusConflict
	case errors.Is(err, runner.ErrUnavailable):
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// handler answers this machine's commands.
func (l *Leader) handler() http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, f func(*http.Request) (any, error)) {
		mux.HandleFunc(pattern, api.Handle(status, f))
	}
	handle("POST /v1/jobs", func(r *http.Request) (any, error) {
		return with(r, func(spec job.Spec) (any, error) { return l.submit(r.Context(), spec) })
	})
	handle("POST /v1/jobs/everywhere", func(r *http.Request) (any, error) {
		return with(r, func(spec job.Spec) (any, error) { return l.submitEverywhere(r.Context(), spec) })
	})
	handle("GET /v1/jobs", func(r *http.Request) (any, error) {
		var all bool
		if err := query(r, "all", &all, strconv.ParseBool); err != nil {
			return nil, err
		}
		return l.list(r.Context(), all, r.URL.Query()["label"])
	})
	handle("POST /v1/jobs/{id}/stop", func(r *http.Request) (any, error) { return l.stop(r.Context(), r.PathValue("id")) })
	handle("GET /v1/jobs/{id}", func(r *http.Request) (any, error) {
		j, _, err := l.find(r.Context(), r.PathValue("id"))
		return j, err
	})
	mux.HandleFunc("GET /v1/jobs/{id}/logs", l.logs)
	mux.HandleFunc("POST /v1/jobs/{id}/exec", func(w http.ResponseWriter, r *http.Request) {
		enter(l, w, r, func(e stream.Exec, on runner.Runner, j job.Job) (stream.Conn, error) {
			return on.Exec(r.Context(), j, e)
		})
	})
	mux.HandleFunc("POST /v1/jobs/{id}/connect", func(w http.ResponseWriter, r *http.Request) {
		enter(l, w, r, func(c api.Connect, on runner.Runner, j job.Job) (stream.Conn, error) {
			if c.Port < 1 || c.Port > 65535 {
				return nil, api.Refuse(fmt.Errorf("%d isn't a port", c.Port))
			}
			return on.Dial(r.Context(), j, c.Port)
		})
	})

	handle("GET /v1/machines", func(*http.Request) (any, error) { return l.listMachines(), nil })
	handle("POST /v1/machines/invite", func(r *http.Request) (any, error) {
		return with(r, func(p api.Invite) (any, error) { return l.invite(r.Context(), p, false) })
	})
	handle("POST /v1/machines/upgrade", func(r *http.Request) (any, error) {
		return with(r, func(p api.Upgrade) (any, error) { return l.askUpgrades(r.Context(), p) })
	})
	handle("POST /v1/machines/approve", func(r *http.Request) (any, error) {
		return with(r, func(p api.Approve) (any, error) { return l.approve(r.Context(), p) })
	})
	handle("POST /v1/machines/{name}/capabilities", func(r *http.Request) (any, error) {
		return with(r, func(p api.Capabilities) (any, error) { return l.setCapabilities(r.PathValue("name"), p) })
	})
	handle("POST /v1/machines/{name}/pause", func(r *http.Request) (any, error) { return l.pause(r.PathValue("name"), true) })
	handle("POST /v1/machines/{name}/resume", func(r *http.Request) (any, error) { return l.pause(r.PathValue("name"), false) })
	handle("POST /v1/machines/{name}/remove", func(r *http.Request) (any, error) {
		return with(r, func(p api.Remove) (any, error) {
			return struct{}{}, l.remove(r.Context(), r.PathValue("name"), p.Force)
		})
	})
	handle("POST /v1/services", func(r *http.Request) (any, error) {
		return with(r, func(spec job.ServiceSpec) (any, error) { return l.runService(r.Context(), spec) })
	})
	handle("GET /v1/services", func(*http.Request) (any, error) { return l.listServices(), nil })
	handle("GET /v1/services/{name}", func(r *http.Request) (any, error) { return l.getService(r.PathValue("name")) })
	for action, f := range map[string]func(context.Context, string) (api.Service, error){"start": l.startService, "stop": l.stopService, "restart": l.restartService, "remove": l.removeService} {
		handle("POST /v1/services/{name}/"+action, func(r *http.Request) (any, error) { return f(r.Context(), r.PathValue("name")) })
	}
	handle("GET /v1/volumes", func(*http.Request) (any, error) { return l.listVolumes(), nil })
	handle("POST /v1/volumes/{name}/add", func(r *http.Request) (any, error) {
		return with(r, func(p api.VolumeAdd) (any, error) { return l.addVolume(r.PathValue("name"), p) })
	})
	handle("POST /v1/volumes/{name}/remove", func(r *http.Request) (any, error) {
		return with(r, func(p api.VolumeRemove) (any, error) { return l.removeVolume(r.PathValue("name"), p) })
	})
	handle("GET /v1/clients", func(*http.Request) (any, error) { return l.listClients(), nil })
	handle("POST /v1/clients/invite", func(r *http.Request) (any, error) {
		return with(r, func(p api.Invite) (any, error) { return l.invite(r.Context(), p, true) })
	})
	handle("POST /v1/clients/approve", func(r *http.Request) (any, error) {
		return with(r, func(p api.ClientApprove) (any, error) { return l.approveClient(r.Context(), p) })
	})
	handle("POST /v1/clients/{name}/remove", func(r *http.Request) (any, error) {
		return struct{}{}, l.removeClient(r.Context(), r.PathValue("name"))
	})
	handle("/", func(r *http.Request) (any, error) {
		return nil, api.Error{Status: http.StatusNotImplemented, Message: fmt.Sprintf("this borgy doesn't know %s %s: if it is of another version, stop it with borgy daemon stop, as jobs go on, and the next command starts another", r.Method, r.URL.Path)}
	})
	return mux
}

// with calls f with a request's body.
func with[P any](r *http.Request, f func(P) (any, error)) (any, error) {
	var p P
	if err := api.Body(r, &p); err != nil {
		return nil, err
	}
	return f(p)
}

// enter answers with a connection into a job that runs, which open makes from the request's body.
func enter[P any](l *Leader, w http.ResponseWriter, r *http.Request, open func(P, runner.Runner, job.Job) (stream.Conn, error)) {
	api.Splice(w, r, status, func() (stream.Conn, error) {
		var p P
		if err := api.Body(r, &p); err != nil {
			return nil, err
		}
		j, e, err := l.find(r.Context(), r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		if j.State != job.Running {
			return nil, api.Error{Status: http.StatusConflict, Message: fmt.Sprintf("job %s doesn't run: it is %s", j.ID, j.State)}
		}
		l.mu.Lock()
		m := e.machine
		l.mu.Unlock()
		return open(p, l.runnerOf(m), j)
	})
}

// query reads one of a request's parameters, if it is there.
func query[T any](r *http.Request, name string, v *T, parse func(string) (T, error)) error {
	values := r.URL.Query()[name]
	if len(values) == 0 {
		return nil
	}
	got, err := parse(values[0])
	if err != nil || len(values) > 1 {
		return api.Refuse(fmt.Errorf("%q isn't a value for %s", values, name))
	}
	*v = got
	return nil
}

// logs sends a job's output from its files, which whatever runs the job writes to, or a copy from its machine.
func (l *Leader) logs(w http.ResponseWriter, r *http.Request) {
	var p api.Logs
	size := func(s string) (int64, error) {
		n, err := strconv.ParseUint(s, 10, 63)
		return int64(n), err
	}
	err := errors.Join(query(r, "follow", &p.Follow, strconv.ParseBool), query(r, "stdout", &p.Stdout, size), query(r, "stderr", &p.Stderr, size))
	if err != nil {
		api.Answer(w, r, status, nil, api.Refuse(err))
		return
	}
	j, e, err := l.find(r.Context(), r.PathValue("id"))
	if err != nil {
		api.Answer(w, r, status, nil, err)
		return
	}
	api.Stream(w, r, func(data func(runner.Piece) error, flush func() error) (api.Output, error) {
		j, err := l.output(r.Context(), j, e, p, data, flush)
		return api.Output{Job: &j}, err
	})
}

func (l *Leader) output(ctx context.Context, j job.Job, e *entry, p api.Logs, data func(runner.Piece) error, flush func() error) (job.Job, error) {
	out := l.dirs.Output(j, p.Stdout, p.Stderr)
	defer out.Close()
	send := func() error { return errors.Join(out.Read(data), flush()) }
	if e != nil && p.Follow {
		for ended := false; !ended; {
			if err := send(); err != nil {
				return j, err
			}
			select {
			case <-ctx.Done():
				return j, ctx.Err()
			case <-e.done:
				ended = true
			case <-time.After(50 * time.Millisecond):
			}
		}
		var err error
		if j, err = l.wait(ctx, e); err != nil {
			return j, err
		}
	}
	return j, send()
}
