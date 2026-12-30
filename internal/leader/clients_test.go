package leader

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/identity"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/worker"
)

func TestClients(t *testing.T) {
	s := open(t)
	l, end := lead(t, s, newFake())
	port := freePort(t)
	invite := func(client bool) api.Invited {
		t.Helper()
		i, err := l.invite(t.Context(), api.Invite{Address: "127.0.0.1", Port: port}, client)
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	invited, workers := invite(true), invite(false)
	if !regexp.MustCompile(`/client \| sh -s \w+$`).MatchString(invited.Command) || !regexp.MustCompile(`/install \| sh -s \w+$`).MatchString(workers.Command) {
		t.Errorf("got %s and %s", invited.Command, workers.Command)
	}
	machine := func() (*api.Client, string) {
		t.Helper()
		id, err := identity.Load(filepath.Join(t.TempDir(), "key"))
		if err != nil {
			t.Fatal(err)
		}
		c := worker.Config{Address: invited.Address, Key: invited.Key}
		return api.NewClient(func(ctx context.Context) (net.Conn, error) { return c.Dial(ctx, id) }), id.Key
	}
	forbidden := func(what string, err error) {
		t.Helper()
		if e, ok := errors.AsType[api.Error](err); !ok || e.Status != http.StatusForbidden {
			t.Errorf("%s: got %v", what, err)
		}
	}
	laptop, _ := machine()
	other, otherKey := machine()
	list := func(c *api.Client) error {
		_, err := c.List(t.Context(), false, nil)
		return err
	}
	forbidden("a stranger", list(laptop))

	// A machine that may run jobs may not submit any, and an invitation is for one or the other.
	_, err := laptop.JoinAsClient(t.Context(), api.ClientHello{Name: "Laptop.lan", Token: workers.Token})
	forbidden("a worker's token", err)
	if _, err := l.admit(t.Context(), otherKey, "", worker.Hello{Name: "w", Token: invited.Token, Info: runner.Info{Protocol: runner.Protocol, CPU: 1}}); err == nil {
		t.Error("a client's token let a worker in")
	}
	if _, err := l.admit(t.Context(), otherKey, "", worker.Hello{Name: "w", Token: workers.Token, Info: runner.Info{Protocol: runner.Protocol, CPU: 1}}); err != nil {
		t.Error(err)
	}
	forbidden("a worker", list(other))

	m, err := laptop.JoinAsClient(t.Context(), api.ClientHello{Name: "Laptop.lan", Token: invited.Token})
	if err != nil || m.Name != "laptop" {
		t.Fatalf("got %+v, %v", m, err)
	}
	// Again, it is the same client, and nobody else is one with this token.
	if m, err = laptop.JoinAsClient(t.Context(), api.ClientHello{Name: "x", Token: invited.Token}); err != nil || m.Name != "laptop" {
		t.Errorf("got %+v, %v", m, err)
	}
	_, err = other.JoinAsClient(t.Context(), api.ClientHello{Name: "x", Token: invited.Token})
	forbidden("a token that was used", err)
	j, err := laptop.Submit(t.Context(), job.Spec{Command: []string{"x"}, CPU: 1000})
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range []api.ClientApprove{{Name: "laptop", Key: otherKey}, {Name: "", Key: otherKey}, {Name: "A b", Key: otherKey}, {Name: "x", Key: "SHA256:x"}, {Name: "x", Key: m.Key}} {
		if _, err := laptop.ApproveClient(t.Context(), p); err == nil {
			t.Errorf("approved %+v", p)
		}
	}
	if _, err := laptop.ApproveClient(t.Context(), api.ClientApprove{Name: "other", Key: otherKey}); err != nil {
		t.Error(err)
	}
	if err := list(other); err != nil {
		t.Error(err)
	}

	// To remove a client cuts what it has open.
	cut := make(chan error, 1)
	go func() {
		_, err := other.Logs(t.Context(), j.ID, api.Logs{Follow: true}, func(api.Output) error { return nil })
		cut <- err
	}()
	if err := laptop.RemoveClient(t.Context(), "nobody"); err == nil {
		t.Error("removed nobody")
	}
	if err := laptop.RemoveClient(t.Context(), "other"); err != nil {
		t.Error(err)
	}
	if err := <-cut; err == nil {
		t.Error("it went on")
	}
	forbidden("a client that was removed", list(other))
	end()

	// The next leader knows them, and has the same key.
	home := l.home
	l, end = lead(t, s, newFake())
	defer end()
	l.home = home
	if err := l.open(t.Context(), ":"+invited.Address[len("127.0.0.1:"):]); err != nil {
		t.Fatal(err)
	}
	clients, err := laptop.Clients(t.Context())
	if err != nil || len(clients) != 1 || clients[0].Name != "laptop" || clients[0].Key != m.Key {
		t.Errorf("got %+v, %v", clients, err)
	}
}
