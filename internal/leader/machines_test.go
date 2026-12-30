package leader

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/identity"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/store"
	"github.com/lachaloupe/borgy/internal/worker"
)

// join adds a machine that is online, or not if f is nil.
func join(t *testing.T, l *Leader, name string, f *fake, info runner.Info) *machine {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	m, err := l.add(t.Context(), "key of "+name, name, "", info)
	if err != nil {
		t.Fatal(err)
	}
	if f != nil {
		m.runner = f
	}
	return m
}

func TestPlaces(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		own := l.machines[0].Name
		pi, tv := newFake(), newFake()
		pi.info = runner.Info{Protocol: runner.Protocol, CPU: 2000, Mem: 50, Capabilities: []string{"arm64"}, Lacks: map[string]string{"docker": "docker sleeps"}}
		join(t, l, "pi", pi, pi.info)
		off := join(t, l, "tv", nil, tv.info)
		if _, err := l.setCapabilities("tv", api.Capabilities{Add: []string{"tv", "tv"}}); err != nil {
			t.Fatal(err)
		}
		submit := func(spec job.Spec) string {
			t.Helper()
			spec.CPU = max(spec.CPU, 1000)
			j, err := l.submit(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			return j.ID
		}
		ran := func(id string, state job.State, machine string) {
			t.Helper()
			if j := want(t, l, id, state); j.Machine != machine {
				t.Errorf("it ran on %q, and not %q", j.Machine, machine)
			}
		}
		command := []string{"x"}
		// A command that doesn't say runs here, though the others are free.
		ran(submit(job.Spec{Command: command, CPU: 4000}), job.Running, own)
		waits := submit(job.Spec{Command: command})
		ran(waits, job.Queued, "")
		ran(submit(job.Spec{Command: command, Needs: []string{"arm64"}}), job.Running, "pi")
		ran(submit(job.Spec{Command: command, Machine: "pi"}), job.Running, "pi")
		// An image goes where Docker is, and waits for a machine that is offline.
		image := submit(job.Spec{Image: "i"})
		named := submit(job.Spec{Command: command, Needs: []string{"tv"}})
		ran(image, job.Queued, "")
		ran(named, job.Queued, "")
		l.mu.Lock()
		off.runner = tv
		off.disconnect = func() {
			tv.mu.Lock()
			defer tv.mu.Unlock()
			tv.down = true
		}
		l.schedule()
		l.mu.Unlock()
		ran(image, job.Running, "tv")
		ran(named, job.Running, "tv")
		ran(waits, job.Queued, "")

		for want, spec := range map[string]job.Spec{
			"there is no machine x":     {Command: command, Machine: "x"},
			"pi: docker sleeps":         {Image: "i", Machine: "pi"},
			"pi: it needs tv":           {Command: command, Needs: []string{"tv", "arm64"}},
			"tv: it needs 5 CPUs":       {Command: command, Needs: []string{"tv"}, CPU: 5000},
			"isn't the name of a machi": {Command: command, Machine: "A"},
		} {
			spec.CPU = max(spec.CPU, 1)
			if _, err := l.submit(t.Context(), spec); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%+v: got %v, want %s", spec, err, want)
			}
		}

		// Docker may start after borgy.
		pi.mu.Lock()
		pi.info = runner.Info{Protocol: runner.Protocol, CPU: 2000, Mem: 50, Capabilities: []string{"arm64", "docker"}}
		pi.mu.Unlock()
		ran(submit(job.Spec{Image: "i", Machine: "pi"}), job.Queued, "")

		jobs, err := l.submitEverywhere(t.Context(), job.Spec{Command: command, CPU: 3000})
		if err != nil || len(jobs) != 2 || jobs[0].Spec.Machine != own || jobs[1].Spec.Machine != "tv" {
			t.Errorf("got %+v, %v", jobs, err)
		}

		// A machine that goes away for good takes its jobs with it.
		if err := l.remove(t.Context(), "tv", false); err == nil {
			t.Error("removed a machine that runs jobs")
		}
		if err := l.remove(t.Context(), "tv", true); err != nil {
			t.Error(err)
		}
		ran(image, job.Lost, "tv")
		if err := l.remove(t.Context(), own, true); err == nil {
			t.Error("removed the leader's machine")
		}
	})
}

// The next leader waits for the jobs of machines that aren't back yet.
func TestNextLeaderMachines(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		pi := newFake()
		join(t, l, "pi", pi, pi.info)
		j, err := l.submit(t.Context(), job.Spec{Command: []string{"x"}, CPU: 3000, Machine: "pi"})
		if err != nil {
			t.Fatal(err)
		}
		want(t, l, j.ID, job.Running)
		end()

		l, end = lead(t, s, f)
		defer end()
		want(t, l, j.ID, job.Running)
		m := l.named("pi")
		if m.freeCPU != 1000 {
			t.Errorf("%d are free", m.freeCPU)
		}
		pi.set(j.ID, runner.Status{Phase: runner.Ended, ExitCode: 3})
		l.mu.Lock()
		m.runner = pi
		l.mu.Unlock()
		if j := want(t, l, j.ID, job.Failed); j.ExitCode != 3 || pi.starts[j.ID] != 1 {
			t.Errorf("got %+v after %d starts", j, pi.starts[j.ID])
		}
	})
}

// A machine that is paused keeps its jobs, and gets no others.
func TestPause(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		own := l.machines[0].Name
		pi := newFake()
		join(t, l, "pi", pi, pi.info)
		submit := func(machine string) (job.Job, error) {
			return l.submit(t.Context(), job.Spec{Command: []string{"x"}, CPU: 3000, Machine: machine})
		}
		running, err := submit("pi")
		if err != nil {
			t.Fatal(err)
		}
		waits, err := submit("pi")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"pi", own} {
			if m, err := l.pause(name, true); err != nil || !m.Paused {
				t.Fatalf("got %+v, %v", m, err)
			}
		}
		if _, err := l.pause("none", true); err == nil {
			t.Error("paused no machine")
		}
		for _, name := range []string{"", "pi"} {
			if _, err := submit(name); err == nil || !strings.Contains(err.Error(), "takes no jobs until borgy machine resume") {
				t.Errorf("got %v", err)
			}
		}
		want(t, l, running.ID, job.Running)
		pi.set(running.ID, runner.Status{Phase: runner.Ended})
		want(t, l, running.ID, job.Succeeded)
		time.Sleep(time.Minute)
		want(t, l, waits.ID, job.Queued)
		end()

		// The next leader knows.
		l, end = lead(t, s, f)
		defer end()
		l.mu.Lock()
		l.named("pi").runner = pi
		l.schedule()
		l.mu.Unlock()
		want(t, l, waits.ID, job.Queued)
		if _, err := l.pause("pi", false); err != nil {
			t.Error(err)
		}
		want(t, l, waits.ID, job.Running)
	})
}

// What would only stop a service is refused, as its machine is paused.
func TestPausedService(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		pi := newFake()
		join(t, l, "pi", pi, pi.info)
		run(t, l, web("web"))
		is(t, l, "web", "running")
		own := l.machines[0].Name
		if _, err := l.pause(own, true); err != nil {
			t.Fatal(err)
		}
		changed := web("web")
		changed.Job.Env = []string{"A=b"}
		_, err := l.runService(t.Context(), changed)
		_, again := l.restartService(t.Context(), "web")
		for _, err := range []error{err, again} {
			if err == nil || !strings.Contains(err.Error(), "takes no jobs") {
				t.Errorf("got %v", err)
			}
		}
		if s := is(t, l, "web", "running"); s.Job.Machine != own || s.Service.Spec.Job.Env != nil {
			t.Errorf("got %+v", s)
		}
		// Nor one that may move, if no other could run it.
		moves := web("moves")
		moves.Move, moves.Job.Needs = true, []string{"tv"}
		if _, err := l.setCapabilities("pi", api.Capabilities{Add: []string{"tv"}}); err != nil {
			t.Fatal(err)
		}
		run(t, l, moves)
		is(t, l, "moves", "running")
		l.pause("pi", true)
		if _, err := l.restartService(t.Context(), "moves"); err == nil {
			t.Error("stopped for nothing")
		}
		is(t, l, "moves", "running")
		l.pause("pi", false)
		if _, err := l.restartService(t.Context(), "moves"); err != nil {
			t.Error(err)
		}
		// Unless it goes elsewhere.
		changed.Job.Machine = "pi"
		run(t, l, changed)
		if s := is(t, l, "web", "running"); s.Job.Machine != "pi" {
			t.Errorf("got %+v", s)
		}
	})
}

// A machine that has yet to be upgraded isn't left out of what is for all.
func TestEverywhereLater(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		l, end := lead(t, s, f)
		defer end()
		pi := newFake()
		pi.info.Protocol = 0
		m := join(t, l, "pi", pi, pi.info)
		spec := job.Spec{Command: []string{"x"}, CPU: 1000}
		jobs, err := l.submitEverywhere(t.Context(), spec)
		if err != nil || len(jobs) != 2 {
			t.Fatalf("got %+v, %v", jobs, err)
		}
		want(t, l, jobs[0].ID, job.Running)
		want(t, l, jobs[1].ID, job.Queued)
		spec.Machine = "pi"
		if _, err := l.submit(t.Context(), spec); err == nil {
			t.Error("another took a job that its borgy may not know")
		}
		pi.mu.Lock()
		pi.info.Protocol = runner.Protocol
		pi.mu.Unlock()
		l.mu.Lock()
		l.update(m, pi.info)
		l.schedule()
		l.mu.Unlock()
		want(t, l, jobs[1].ID, job.Running)
	})
}

// The leader may listen on one address only, on the same port, and whoever is connected stays so.
func TestListen(t *testing.T) {
	l, end := lead(t, open(t), newFake())
	defer end()
	port := freePort(t)
	invite := func(p api.Invite) (string, error) {
		p.Port = port
		i, err := l.invite(t.Context(), p, false)
		return i.Address, err
	}
	at := func() string { return l.door.ln.Addr().(*net.TCPAddr).IP.String() }
	get := func(client *http.Client) error {
		resp, err := client.Get(fmt.Sprintf("https://127.0.0.1:%d/install", port))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	browser := func() *http.Client {
		return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	}
	if got, err := invite(api.Invite{Address: "me"}); err != nil || got != net.JoinHostPort("me", strconv.Itoa(port)) || at() != "::" {
		t.Fatalf("got %s, %v at %s", got, err, at())
	}
	stays := browser()
	if err := get(stays); err != nil {
		t.Fatal(err)
	}
	if got, err := invite(api.Invite{Listen: "127.0.0.1"}); err != nil || got != fmt.Sprintf("127.0.0.1:%d", port) || at() != "127.0.0.1" {
		t.Errorf("got %s, %v at %s", got, err, at())
	}
	// None of these changes anything.
	if _, err := invite(api.Invite{}); err != nil || at() != "127.0.0.1" {
		t.Errorf("got %v at %s", err, at())
	}
	for _, bad := range []string{"localhost", "192.0.2.1"} {
		if _, err := invite(api.Invite{Listen: bad}); err == nil {
			t.Errorf("listens on %s", bad)
		}
	}
	if err := errors.Join(get(browser()), get(stays)); err != nil || at() != "127.0.0.1" {
		t.Errorf("got %v at %s", err, at())
	}
	if saved, err := l.store.Listen(t.Context()); err != nil || saved != fmt.Sprintf("127.0.0.1:%d", port) {
		t.Errorf("got %s, %v", saved, err)
	}
	if got, err := invite(api.Invite{Listen: "0.0.0.0"}); err != nil || strings.HasPrefix(got, "0.0.0.0") || at() != "0.0.0.0" {
		t.Errorf("got %s, %v at %s", got, err, at())
	}
	if _, err := invite(api.Invite{Listen: "::", Address: "me"}); err != nil || at() != "::" {
		t.Errorf("got %v at %s", err, at())
	}
}

func TestMachineName(t *testing.T) {
	for host, want := range map[string]string{"Pi-4.lan": "pi-4", "Eric's Mac": "eric-s-mac", "": "machine", "é": "machine", strings.Repeat("a", 90): strings.Repeat("a", 40)} {
		if got := MachineName(host); got != want || !job.ValidName(got) {
			t.Errorf("%q: got %q", host, got)
		}
	}
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 1000 {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("never ", what)
}

func TestJoin(t *testing.T) {
	l, end := lead(t, open(t), newFake())
	defer end()
	invited, err := l.invite(t.Context(), api.Invite{Address: "127.0.0.1", Port: freePort(t), Name: "first"}, false)
	if err != nil {
		t.Fatal(err)
	}
	parts := regexp.MustCompile(`--pinnedpubkey '(.*)' https://(.*)/install \| sh -s (\w+)$`).FindStringSubmatch(invited.Command)
	if parts == nil || parts[1] != identity.CurlPin(l.door.id.Key) {
		t.Fatalf("got %s", invited.Command)
	}
	address, token := parts[2], parts[3]
	state := func(key string) string {
		for _, m := range l.listMachines() {
			if m.Key == key {
				return m.Name + " " + string(m.State)
			}
		}
		return ""
	}
	// work has another machine work for the leader, and returns its key.
	work := func(token, leaderKey string) (key string, end func()) {
		home := t.TempDir()
		id, err := identity.Load(filepath.Join(home, worker.KeyFile))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan error, 1)
		dirs := runner.Dirs(filepath.Join(home, "jobs"))
		local := &runner.Local{Command: runner.Command{Dirs: dirs}, Docker: runner.Docker{Dirs: dirs}}
		go func() {
			ended <- worker.Run(ctx, home, filepath.Join(home, "s"), &worker.Config{Address: address, Key: leaderKey, Token: token}, local)
		}()
		return id.Key, func() {
			cancel()
			if err := <-ended; err != nil {
				t.Error("worker:", err)
			}
		}
	}

	first, end1 := work(token, l.door.id.Key)
	eventually(t, "online", func() bool { return state(first) == "first online" })
	// The token works once.
	second, end2 := work(token, l.door.id.Key)
	eventually(t, "pending", func() bool { return strings.HasSuffix(state(second), " pending") })
	if _, err := l.approve(t.Context(), api.Approve{Machine: "nobody"}); err == nil {
		t.Error("approved nobody")
	}
	if _, err := l.approve(t.Context(), api.Approve{Machine: second[:20], Name: "first"}); err == nil {
		t.Error("two machines of the same name")
	}
	if _, err := l.approve(t.Context(), api.Approve{Machine: second[:20], Name: "second"}); err != nil {
		t.Error(err)
	}
	eventually(t, "online", func() bool { return state(second) == "second online" })
	end2()
	eventually(t, "offline", func() bool { return state(second) == "second offline" })
	// A machine that obeys another leader doesn't come to this one.
	third, end3 := work("", second)
	time.Sleep(200 * time.Millisecond)
	if got := state(third); got != "" {
		t.Errorf("got %s", got)
	}
	end3()
	if err := l.remove(t.Context(), "first", false); err != nil {
		t.Error(err)
	}
	eventually(t, "asks again", func() bool { return strings.HasSuffix(state(first), " pending") })
	end1()

	// Whoever asks gets borgy, and nothing else.
	l.exe = filepath.Join(l.home, "none")
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	for _, c := range []struct {
		method, path string
		status       int
		want         string
	}{
		{"GET", "/install", 200, "leader='" + address + "'"},
		{"GET", "/borgy/plan9-386", 404, "put borgy-plan9-386 in dist/devel"},
		{"GET", "/borgy/..%2F..%2Fborgy.db", 404, ""},
		{"GET", "/v1/jobs", 401, "show its key"},
		{"POST", "/v1/jobs", 401, "show its key"},
		{"POST", "/v1/clients/join", 401, "show its key"},
		{"POST", "/v1/clients/approve", 401, "show its key"},
		{"GET", "/client", 200, "context add "},
		{"POST", "/v1/connect", 401, "show its key"},
	} {
		req, err := http.NewRequest(c.method, "https://"+address+c.path, strings.NewReader(`{"name":"x","info":{"cpu":1,"mem":1}}`))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.status || !strings.Contains(string(body), c.want) || slices.Contains(body, 0) {
			t.Errorf("%s %s: got %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}
	req, _ := http.NewRequest("GET", "https://"+address+"/install", nil)
	req.Host = "x';reboot;'"
	if resp, err := client.Do(req); err == nil {
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("got %d", resp.StatusCode)
		}
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}
