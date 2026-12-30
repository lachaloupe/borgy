package leader

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/identity"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/store"
)

// clientMachine is a machine whose commands may go to this cluster.
type clientMachine struct {
	store.Client
	// removed ends once it may not anymore.
	removed context.Context
	remove  func()
}

func newClient(c store.Client) *clientMachine {
	ctx, cancel := context.WithCancel(context.Background())
	return &clientMachine{c, ctx, cancel}
}

// client returns the client that has key, or nil. l.mu is locked.
func (l *Leader) client(key string) *clientMachine {
	for _, c := range l.clients {
		if key != "" && c.Key == key {
			return c
		}
	}
	return nil
}

// addClient adds a client, by the name asked, or else by its own, or one close to it. l.mu is locked.
func (l *Leader) addClient(ctx context.Context, key, asked, own string) (api.ClientMachine, error) {
	named := func(name string) bool {
		return slices.ContainsFunc(l.clients, func(c *clientMachine) bool { return c.Name == name })
	}
	name := asked
	if asked == "" {
		name = MachineName(own)
	}
	if !job.ValidName(name) {
		return api.ClientMachine{}, api.Refuse(fmt.Errorf("%q isn't a name for a machine", name))
	}
	for n := 2; named(name); n++ {
		if asked != "" {
			return api.ClientMachine{}, api.Refuse(fmt.Errorf("there is a client %s already", name))
		}
		name = MachineName(own) + "-" + strconv.Itoa(n)
	}
	c := newClient(store.Client{Name: name, Key: key, Added: time.Now()})
	if err := l.store.AddClient(ctx, c.Client); err != nil {
		return api.ClientMachine{}, err
	}
	l.clients = append(l.clients, c)
	slog.Info("a client joins", "name", name, "key", key)
	return api.ClientMachine(c.Client), nil
}

func (l *Leader) listClients() []api.ClientMachine {
	l.mu.Lock()
	defer l.mu.Unlock()
	clients := []api.ClientMachine{}
	for _, c := range l.clients {
		clients = append(clients, api.ClientMachine(c.Client))
	}
	return clients
}

func (l *Leader) approveClient(ctx context.Context, p api.ClientApprove) (api.ClientMachine, error) {
	if err := identity.CheckKey(p.Key); err != nil {
		return api.ClientMachine{}, api.Refuse(err)
	}
	if p.Name == "" {
		return api.ClientMachine{}, api.Refuse(errors.New("it needs a name"))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if c := l.client(p.Key); c != nil {
		return api.ClientMachine{}, api.Refuse(fmt.Errorf("it is the client %s already", c.Name))
	}
	return l.addClient(ctx, p.Key, p.Name, "")
}

func (l *Leader) removeClient(ctx context.Context, name string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.IndexFunc(l.clients, func(c *clientMachine) bool { return c.Name == name })
	if i < 0 {
		return api.Error{Status: http.StatusNotFound, Message: fmt.Sprintf("there is no client %s", name)}
	}
	if err := l.store.RemoveClient(ctx, l.clients[i].Key); err != nil {
		return err
	}
	l.clients[i].remove()
	l.clients = slices.Delete(l.clients, i, i+1)
	return nil
}

// noAccess is for a machine that may not do anything here.
func noAccess(why string) error {
	return api.Error{Status: http.StatusForbidden, Message: why + ": on the leader, borgy client approve lets it, with the key that borgy context add says here"}
}

// joinClient takes a client that has an invitation's token.
func (l *Leader) joinClient(r *http.Request) (any, error) {
	key := identity.Peer(r.TLS)
	if key == "" {
		return nil, errNoKey
	}
	return with(r, func(h api.ClientHello) (any, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.prune()
		if c := l.client(key); c != nil {
			return api.ClientMachine(c.Client), nil
		}
		i, ok := l.invites[h.Token]
		if !ok || !i.client {
			return nil, noAccess("the invitation was used, or is too old")
		}
		c, err := l.addClient(r.Context(), key, i.name, h.Name)
		if err == nil {
			delete(l.invites, h.Token)
		}
		return c, err
	})
}

var errNoKey = api.Error{Status: http.StatusUnauthorized, Message: "a machine must show its key"}

// clientsOnly has h answer clients only, until they are removed.
func (l *Leader) clientsOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := identity.Peer(r.TLS)
		l.mu.Lock()
		c := l.client(key)
		l.mu.Unlock()
		if key == "" {
			api.Answer(w, r, status, nil, errNoKey)
			return
		} else if c == nil {
			api.Answer(w, r, status, nil, noAccess("this machine may not use this cluster"))
			return
		}
		// A job's output may last for days.
		http.NewResponseController(w).SetReadDeadline(time.Time{})
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(c.removed, cancel)()
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}
