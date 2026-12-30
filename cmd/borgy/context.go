package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"text/tabwriter"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/identity"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/leader"
	"github.com/lachaloupe/borgy/internal/worker"
	"github.com/lachaloupe/cli"
)

const (
	contextsFile = "contexts.json"
	// localContext is this machine's own cluster.
	localContext = "local"
	// away is how long a command waits for a leader that it reached before, such as while it restarts.
	away = time.Minute
)

// Contexts are the clusters that commands may go to, besides this machine's own.
type Contexts struct {
	// Current is the name of the one that they go to, or empty for this machine's own.
	Current  string    `json:"current,omitempty"`
	Contexts []Context `json:"contexts"`
}

// Context is a cluster, and how to reach it.
type Context struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	// Key is its leader's.
	Key string `json:"key"`
}

func readContexts(dir string) (c Contexts, err error) {
	data, err := os.ReadFile(filepath.Join(dir, contextsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	} else if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("%s: %w", filepath.Join(dir, contextsFile), err)
	}
	return c, nil
}

func (c *Contexts) write(dir string) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, contextsFile)
	if err := os.WriteFile(path+".tmp", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// find returns the context that has the name, or nil for this machine's own cluster.
func (c *Contexts) find(name string) (*Context, error) {
	if name == localContext || name == "" {
		return nil, nil
	}
	i := slices.IndexFunc(c.Contexts, func(o Context) bool { return o.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("there is no context %s: see borgy context list", name)
	}
	return &c.Contexts[i], nil
}

// current returns the context that this command goes to, or nil for this machine's own cluster.
func current(ctx context.Context) (*Context, error) {
	dir, err := home(ctx)
	if err != nil {
		return nil, err
	}
	c, err := readContexts(dir)
	if err != nil {
		return nil, err
	}
	return c.find(cmp.Or(BorgyArgsFrom(ctx).Context, c.Current))
}

// connect returns a client of the cluster that this command goes to.
func connect(ctx context.Context) (*api.Client, error) {
	c, err := current(ctx)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return connectLocal(ctx)
	}
	return c.connect(ctx)
}

func (c *Context) connect(ctx context.Context) (*api.Client, error) {
	dir, err := home(ctx)
	if err != nil {
		return nil, err
	}
	id, err := identity.Load(filepath.Join(dir, worker.KeyFile))
	if err != nil {
		return nil, err
	}
	config := worker.Config{Address: c.Address, Key: c.Key}
	var reached atomic.Bool
	return api.NewClient(func(ctx context.Context) (net.Conn, error) {
		start := time.Now()
		for {
			conn, err := config.Dial(ctx, id)
			if err == nil {
				reached.Store(true)
				return conn, nil
			}
			if !reached.Load() || time.Since(start) > away || ctx.Err() != nil {
				return nil, leaderError{fmt.Errorf("can't reach %s: %w", c.Name, err)}
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}), nil
}

type ContextAddArgs struct {
	// Name for the cluster, here.
	//cli:arg
	//cli:required
	Name string

	// The cluster's leader, HOST or HOST:PORT.
	//cli:arg
	//cli:required
	Leader string

	// The leader's key, as borgy client add there says: commands go to no other machine.
	//cli:required
	Key string

	// What borgy client add gave: without one, someone approves this machine on the leader.
	Token string
}

// RunContextAdd has this machine's commands go to another cluster.
// borgy client add, on that cluster's leader, says how to install borgy and add it at once.
func RunContextAdd(ctx context.Context, args ContextAddArgs) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	if err := identity.CheckKey(args.Key); err != nil {
		return err
	}
	if !job.ValidName(args.Name) || args.Name == localContext {
		return fmt.Errorf("%q isn't a name for another cluster", args.Name)
	}
	contexts, err := readContexts(dir)
	if err != nil {
		return err
	}
	added := Context{Name: args.Name, Address: leaderAddress(args.Leader), Key: args.Key}
	if old, err := contexts.find(args.Name); err != nil {
		contexts.Contexts = append(contexts.Contexts, added)
	} else if old.Key != added.Key {
		return fmt.Errorf("the context %s is another cluster: take another name, or remove it first", args.Name)
	} else {
		*old = added
	}
	c, err := added.connect(ctx)
	if err != nil {
		return err
	}
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	if args.Token != "" {
		_, err = c.JoinAsClient(ctx, api.ClientHello{Name: host, Token: args.Token})
	} else {
		_, err = c.Machines(ctx)
	}
	waits := ""
	if e, ok := errors.AsType[api.Error](err); ok && e.Status == http.StatusForbidden {
		id, err := identity.Load(filepath.Join(dir, worker.KeyFile))
		if err != nil {
			return err
		}
		waits = fmt.Sprintf("%s has yet to approve this machine, with this command there:\n\n  borgy client approve %s %s\n\n", args.Name, leader.MachineName(host), id.Key)
	} else if err != nil {
		return err
	}
	contexts.Current = args.Name
	if err := contexts.write(dir); err != nil {
		return err
	}
	_, err = fmt.Fprintf(cli.Stdout(ctx), "%sborgy's commands go to %s from now on; borgy context switch %s has them go to this machine's own cluster\n", waits, args.Name, localContext)
	return err
}

// RunContextList lists the clusters that commands may go to: * is the one they go to now.
func RunContextList(ctx context.Context) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	c, err := readContexts(dir)
	if err != nil {
		return err
	}
	now := cmp.Or(BorgyArgsFrom(ctx).Context, c.Current, localContext)
	w := tabwriter.NewWriter(cli.Stdout(ctx), 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "\tNAME\tADDRESS\tKEY")
	for _, o := range append([]Context{{Name: localContext, Address: "-", Key: "-"}}, c.Contexts...) {
		mark := ""
		if o.Name == now {
			mark = "*"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", mark, o.Name, o.Address, o.Key)
	}
	return w.Flush()
}

type ContextSwitchArgs struct {
	// Context, or local for this machine's own cluster.
	//cli:arg
	//cli:required
	Name string
}

// RunContextSwitch has commands go to another cluster, unless they have --context.
func RunContextSwitch(ctx context.Context, args ContextSwitchArgs) error {
	return changeContexts(ctx, func(c *Contexts) error {
		found, err := c.find(args.Name)
		c.Current = ""
		if found != nil {
			c.Current = found.Name
		}
		return err
	})
}

type ContextRemoveArgs struct {
	//cli:arg
	//cli:required
	Name string
}

// RunContextRemove forgets a cluster; borgy client remove there has it take no more commands from this machine.
func RunContextRemove(ctx context.Context, args ContextRemoveArgs) error {
	return changeContexts(ctx, func(c *Contexts) error {
		found, err := c.find(args.Name)
		if err != nil {
			return err
		} else if found == nil {
			return errors.New("it is this machine's own cluster")
		}
		c.Contexts = slices.DeleteFunc(c.Contexts, func(o Context) bool { return o.Name == args.Name })
		if c.Current == args.Name {
			c.Current = ""
		}
		return nil
	})
}

func changeContexts(ctx context.Context, change func(*Contexts) error) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	c, err := readContexts(dir)
	if err != nil {
		return err
	}
	if err := change(&c); err != nil {
		return err
	}
	return c.write(dir)
}
