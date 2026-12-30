package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/identity"
	"github.com/lachaloupe/borgy/internal/leader"
	"github.com/lachaloupe/borgy/internal/service"
	"github.com/lachaloupe/borgy/internal/worker"
	"github.com/lachaloupe/cli"
)

type MachineAddArgs struct {
	// Name for the machine: by default, its own.
	Name string

	// Where the machine finds this one, HOST or HOST:PORT: by default, its address on the network.
	Address string

	// IP address of this machine to listen on, such as a VPN's: where it listens already by default, or on all of them, as :: also says.
	Listen string

	// Port to listen on, for all machines: the one it listens on already by default, or 2017.
	Port int
}

// RunMachineAdd prints a command to run on another machine, once and within an hour: it installs borgy from here, and has the machine run jobs for this one.
func RunMachineAdd(ctx context.Context, args MachineAddArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	i, err := c.Invite(ctx, api.Invite{Name: args.Name, Address: args.Address, Listen: args.Listen, Port: args.Port})
	if err != nil {
		return err
	}
	fmt.Fprintf(cli.Stderr(ctx), "Run this on the machine before %s; with sudo sh instead of sh, its jobs run as root.\nIf it has borgy already: borgy join %s --key %s --token %s\n\n", i.Expires.Local().Format("15:04"), i.Address, i.Key, i.Token)
	_, err = fmt.Fprintln(cli.Stdout(ctx), i.Command)
	return err
}

// RunMachineList lists the machines, and those that ask to join.
func RunMachineList(ctx context.Context) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	machines, err := c.Machines(ctx)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(cli.Stdout(ctx), 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSTATE\tVERSION\tFREE CPU\tFREE MEM\tFREE GPU\tCAPABILITIES\tADDRESS\tKEY")
	for _, m := range machines {
		cpu := func(n int64) string { return strconv.FormatFloat(float64(n)/1000, 'f', -1, 64) }
		state := string(m.State)
		if m.Paused {
			state += ",paused"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s/%s\t%s/%s\t%s\t%s\t%s\t%s\n", m.Name, state, version(m), cpu(m.FreeCPU), cpu(m.CPU), Size(max(m.FreeMem, 0)), Size(m.Mem), gpus(m),
			printable(strings.Join(m.Capabilities, ",")), cmp.Or(m.Address, "-"), cmp.Or(m.Key, "-"))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, m := range machines {
		if m.Problem != "" {
			fmt.Fprintf(cli.Stderr(ctx), "borgy: %s isn't upgraded: %s\n", m.Name, printable(m.Problem))
		}
	}
	return nil
}

// version is a machine's, and the one that it is getting.
func version(m api.Machine) string {
	v := printable(cmp.Or(m.Version, "-"))
	if m.Next != "" {
		v += ">" + m.Next
	}
	return v
}

type MachineUpgradeArgs struct {
	// Machine to upgrade: all of them by default.
	//cli:arg
	Machine string

	// Whether the leader upgrades its machines by itself, on or off, instead of upgrading any now.
	Automatic string
}

// RunMachineUpgrade has machines run the leader's version of borgy, one at a time, and again if one failed: their jobs go on.
// The leader does it by itself, unless --automatic=off.
func RunMachineUpgrade(ctx context.Context, args MachineUpgradeArgs) error {
	p := api.Upgrade{Machine: args.Machine}
	switch args.Automatic {
	case "":
	case "on", "off":
		on := args.Automatic == "on"
		p.Automatic = &on
	default:
		return fmt.Errorf("--automatic is on or off, not %q", args.Automatic)
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	u, err := c.UpgradeMachines(ctx, p)
	if err != nil {
		return err
	}
	switch {
	case p.Automatic != nil:
		_, err = fmt.Fprintf(cli.Stdout(ctx), "automatic upgrades are %s\n", args.Automatic)
	case len(u.Machines) == 0:
		_, err = fmt.Fprintf(cli.Stdout(ctx), "nothing to upgrade to %s\n", u.Version)
	default:
		_, err = fmt.Fprintf(cli.Stdout(ctx), "to %s, one at a time: %s\nborgy machine list says how it goes\n", u.Version, strings.Join(u.Machines, " "))
	}
	return err
}

// gpus says how many GPUs of a machine are free, and which it has.
func gpus(m api.Machine) string {
	if len(m.GPUs) == 0 {
		return "-"
	}
	var names []string
	for _, g := range m.GPUs {
		names = append(names, printable(g.Name))
	}
	return fmt.Sprintf("%d/%d %s", m.FreeGPU, len(m.GPUs), strings.Join(slices.Compact(slices.Sorted(slices.Values(names))), ", "))
}

type MachineApproveArgs struct {
	// Machine that asks to join, by its name, or its key or the start of it: compare the key with what the machine says.
	//cli:arg
	//cli:required
	Machine string

	// Another name for it.
	Name string
}

// RunMachineApprove has a machine that asks to join run jobs.
func RunMachineApprove(ctx context.Context, args MachineApproveArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	m, err := c.Approve(ctx, api.Approve{Machine: args.Machine, Name: args.Name})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(cli.Stdout(ctx), "%s joins, with the key %s\n", m.Name, m.Key)
	return err
}

type MachineCapabilitiesArgs struct {
	//cli:arg
	//cli:required
	Machine string

	// Capability that the machine has, for jobs that need it, such as tv.
	Add []string

	// Capability that it doesn't have anymore.
	Remove []string
}

// RunMachineCapabilities changes what a machine is known to have, besides what borgy finds by itself.
func RunMachineCapabilities(ctx context.Context, args MachineCapabilitiesArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	m, err := c.SetCapabilities(ctx, args.Machine, api.Capabilities{Add: args.Add, Remove: args.Remove})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cli.Stdout(ctx), strings.Join(m.Capabilities, " "))
	return err
}

type MachineNameArgs struct {
	//cli:arg
	//cli:required
	Machine string
}

// RunMachinePause has a machine get no more jobs, even those that name it: those that it has go on, and services stay.
func RunMachinePause(ctx context.Context, args MachineNameArgs) error {
	return pauseMachine(ctx, args.Machine, true)
}

// RunMachineResume has a machine get jobs again.
func RunMachineResume(ctx context.Context, args MachineNameArgs) error {
	return pauseMachine(ctx, args.Machine, false)
}

func pauseMachine(ctx context.Context, name string, paused bool) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	m, err := c.PauseMachine(ctx, name, paused)
	if err != nil {
		return err
	}
	says := "takes jobs"
	if m.Paused {
		says = "takes no more jobs"
	}
	_, err = fmt.Fprintf(cli.Stdout(ctx), "%s %s\n", m.Name, says)
	return err
}

type MachineRemoveArgs struct {
	//cli:arg
	//cli:required
	Machine string

	// Remove it even if jobs run there: they are lost.
	Force bool
}

// RunMachineRemove has a machine run no more jobs.
func RunMachineRemove(ctx context.Context, args MachineRemoveArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	return c.RemoveMachine(ctx, args.Machine, api.Remove{Force: args.Force})
}

type JoinArgs struct {
	// Leader to work for, HOST or HOST:PORT.
	//cli:arg
	//cli:required
	Leader string

	// The leader's key, as borgy machine add there says: no other machine is obeyed.
	//cli:required
	Key string

	// What borgy machine add gave: without one, someone approves this machine on the leader.
	Token string
}

// leaderAddress is where HOST or HOST:PORT is.
func leaderAddress(s string) string {
	if _, _, err := net.SplitHostPort(s); err != nil {
		return net.JoinHostPort(strings.Trim(s, "[]"), "2017")
	}
	return s
}

// RunJoin has this machine run jobs for a leader on another, as you, or as root with sudo.
// borgy machine add, on the leader, says how to install borgy and join at once.
func RunJoin(ctx context.Context, args JoinArgs) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	if err := identity.CheckKey(args.Key); err != nil {
		return err
	}
	config := &worker.Config{Address: leaderAddress(args.Leader), Key: args.Key, Token: args.Token}
	old, err := worker.ReadConfig(dir)
	if err != nil {
		return err
	}
	if old != nil && old.Key != config.Key {
		return fmt.Errorf("this machine works for %s: run borgy leave first", old.Address)
	}
	if old == nil {
		if err := unused(ctx, dir); err != nil {
			return err
		}
	}
	id, err := identity.Load(filepath.Join(dir, worker.KeyFile))
	if err != nil {
		return err
	}
	conn, err := config.Dial(ctx, id)
	if err != nil {
		return err
	}
	conn.Close()
	if err := config.Write(dir); err != nil {
		return err
	}
	if err := restart(ctx, dir); err != nil {
		return err
	}
	return joined(ctx)
}

// unused checks that the machine's own cluster, if it has one, has nothing to lose.
func unused(ctx context.Context, dir string) error {
	if has, err := leader.HasCluster(dir); err != nil || !has {
		return err
	}
	c, err := connectLocal(ctx)
	if err != nil {
		return err
	}
	jobs, err := c.List(ctx, false, nil)
	if err != nil {
		return err
	}
	machines, err := c.Machines(ctx)
	if err != nil {
		return err
	}
	if len(jobs) > 0 {
		return errors.New("this machine has jobs of its own: stop them, or wait for them to end")
	}
	services, err := c.Services(ctx)
	if err != nil {
		return err
	}
	if len(services) > 0 {
		return errors.New("this machine has services of its own: remove them first")
	}
	if len(machines) > 1 {
		return errors.New("this machine has others that work for it: remove them first")
	}
	return nil
}

// restart restarts the daemon: as a service, if the machine can have one.
func restart(ctx context.Context, dir string) error {
	problem := service.Check()
	if problem == nil {
		return installDaemon(ctx, dir)
	}
	fmt.Fprintf(cli.Stderr(ctx), "borgy: it won't start with the machine: %v\n", problem)
	if _, err := stopDaemon(ctx, dir); err != nil {
		return err
	}
	c, err := dialOrStart(ctx, dir)
	if err == nil {
		c.Close()
	}
	return err
}

// joined waits for the leader to take this machine, or to say that someone must approve it.
func joined(ctx context.Context) error {
	c, err := connectLocal(ctx)
	if err != nil {
		return err
	}
	var w api.Worker
	err = poll(ctx, 20*time.Second, "", func() (bool, error) {
		w, err = c.Worker(ctx)
		return w.State == api.Online || w.State == api.Pending, err
	})
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case w.State == api.Online:
		_, err = fmt.Fprintf(cli.Stdout(ctx), "this machine works for %s, as %s\n", w.Leader, w.Name)
		return err
	case w.State == api.Pending:
		_, err = fmt.Fprintf(cli.Stdout(ctx), "this machine waits for %s to approve it, with this command there:\n\n  borgy machine approve %s\n", w.Leader, w.Key)
		return err
	case w.Error != "":
		return fmt.Errorf("it still tries to join: %s", w.Error)
	}
	return err
}

// RunLeave has this machine work for itself again: jobs that run on it go on, but its leader hears no more of them.
func RunLeave(ctx context.Context) error {
	dir, err := home(ctx)
	if err != nil {
		return err
	}
	if err := worker.RemoveConfig(dir); errors.Is(err, os.ErrNotExist) {
		return errors.New("this machine works for no leader")
	} else if err != nil {
		return err
	}
	if _, err := stopDaemon(ctx, dir); err != nil {
		return err
	}
	_, err = fmt.Fprintln(cli.Stdout(ctx), "this machine works for itself; on the leader, borgy machine remove has it forgotten")
	return err
}
