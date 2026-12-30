package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s := open(t, path)
	ctx := t.Context()
	now := time.UnixMilli(time.Now().UnixMilli())
	a := job.Job{ID: "aa1", Account: "x", Owner: "y", Spec: job.Spec{Command: []string{"true"}, Env: []string{"a=b"}, CPU: 500}, State: job.Queued, Created: now}
	b := job.Job{ID: "ab2", Spec: job.Spec{Image: "i", Mem: 5}, State: job.Running, Created: now, Started: now}
	for _, j := range []job.Job{a, b} {
		if err := s.Add(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Add(ctx, a); err == nil {
		t.Error("the same job twice")
	}
	b.Given = job.Given{GPUs: []string{"g"}, Volumes: map[string]string{"v": "/v"}}
	b.State, b.Stop, b.ExitCode, b.Error, b.Ended, b.Remains = job.Stopped, true, 143, "why", now, true
	if err := s.Update(ctx, b); err != nil {
		t.Fatal(err)
	}
	cluster := s.Cluster
	s.Close()

	s = open(t, path)
	if s.Cluster != cluster || len(cluster) != 16 {
		t.Errorf("cluster %q, then %q", cluster, s.Cluster)
	}
	if all, err := s.All(ctx); err != nil || !reflect.DeepEqual(all, []job.Job{a, b}) {
		t.Errorf("all: got %+v, %v", all, err)
	}
	if active, err := s.Active(ctx); err != nil || !reflect.DeepEqual(active, []job.Job{a}) {
		t.Errorf("active: got %+v, %v", active, err)
	}
	if left, err := s.Remaining(ctx); err != nil || !reflect.DeepEqual(left, []job.Job{b}) {
		t.Errorf("remaining: got %+v, %v", left, err)
	}
	if j, err := s.Get(ctx, "ab"); err != nil || j.ID != "ab2" {
		t.Errorf("get: got %+v, %v", j, err)
	}
	for _, id := range []string{"", "%", "a%", "c", "ab23"} {
		if _, err := s.Get(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("get %q: got %v", id, err)
		}
	}
	if _, err := s.Get(ctx, "a"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("get two: got %v", err)
	}
}

func TestPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	open(t, path)
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("got %v, %v", info.Mode(), err)
	}
}

func TestNewer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s := open(t, path)
	if _, err := s.db.Exec("PRAGMA user_version = 1000"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(path); err == nil {
		t.Error("opened a newer database")
	}
}

// An upgrade leaves the database as it was in another file, which the borgy before can use.
func TestBackup(t *testing.T) {
	all := migrations
	defer func() { migrations = all }()
	path := filepath.Join(t.TempDir(), "db")
	s := open(t, path)
	if err := s.Add(t.Context(), job.Job{ID: "a", State: job.Queued}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	migrations = append(all[:len(all):len(all)], "ALTER TABLE cluster ADD COLUMN x TEXT;")
	s = open(t, path)
	if _, err := s.db.Exec("UPDATE cluster SET x = 'y'"); err != nil {
		t.Error(err)
	}
	old := fmt.Sprintf("%s.v%d", path, len(all))
	if info, err := os.Stat(old); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("got %v, %v", info, err)
	}
	migrations = all
	if j, err := open(t, old).Get(t.Context(), "a"); err != nil || j.ID != "a" {
		t.Errorf("got %+v, %v", j, err)
	}
}

func TestSetUpgrades(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "db"))
	for _, want := range []bool{true, false} {
		if on, err := s.Upgrades(t.Context()); err != nil || on != want {
			t.Errorf("got %v, %v", on, err)
		}
		if err := s.SetUpgrades(t.Context(), false); err != nil {
			t.Error(err)
		}
	}
}

func TestMachines(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	a := Machine{Name: "a", Info: runner.Info{CPU: 1, Mem: 2, GPUs: []runner.GPU{{ID: "g", Mem: 3}}, Capabilities: []string{"linux"}, Lacks: map[string]string{"docker": "no"}}}
	b := Machine{Name: "b", Key: "k", Capabilities: []string{"tv"}, Volumes: map[string]string{"v": "/v"}, Paused: true}
	for _, m := range []Machine{a, {Name: "b", Key: "k"}, b} {
		if err := s.SaveMachine(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveMachine(ctx, Machine{Name: "b", Key: "other"}); err == nil {
		t.Error("two machines of the same name")
	}
	if got, err := s.Machines(ctx); err != nil || !reflect.DeepEqual(got, []Machine{a, b}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if err := s.RemoveMachine(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Machines(ctx); err != nil || len(got) != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
	if err := s.SetListen(ctx, ":1"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Listen(ctx); err != nil || got != ":1" {
		t.Errorf("got %s, %v", got, err)
	}
}

func TestServices(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	a := job.Service{Account: "x", Owner: "y", Spec: job.ServiceSpec{Name: "a", Publish: []job.Publish{{Port: 1, To: 2}}}, Created: time.UnixMilli(5)}
	b := job.Service{Spec: job.ServiceSpec{Name: "b"}}
	for _, v := range []job.Service{a, b} {
		if err := s.SaveService(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	a.Stopped, a.Machine, a.Spec.Move = true, "m", true
	if err := s.SaveService(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveService(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Services(ctx); err != nil || !reflect.DeepEqual(got, []job.Service{a}) {
		t.Errorf("got %+v, %v", got, err)
	}
	for _, id := range []string{"1", "2", "3"} {
		if err := s.Add(ctx, job.Job{ID: id, Service: "a"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(s.Add(ctx, job.Job{ID: "4"}), s.Delete(ctx, "2")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ServiceJobs(ctx, "a"); err != nil || len(got) != 2 || got[0].ID != "3" || got[0].Service != "a" || got[1].ID != "1" {
		t.Errorf("got %+v, %v", got, err)
	}
}
