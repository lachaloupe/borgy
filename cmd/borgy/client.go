package main

import (
	"context"
	"fmt"
	"text/tabwriter"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/cli"
)

type ClientAddArgs struct {
	// Name for the machine: by default, its own.
	Name string

	// Where the machine finds the leader, HOST or HOST:PORT: by default, its address on the network.
	Address string

	// IP address of this machine to listen on, such as a VPN's: where it listens already by default, or on all of them, as :: also says.
	Listen string

	// Port to listen on, for all machines: the one it listens on already by default, or 2017.
	Port int
}

// RunClientAdd prints a command to run on another machine, such as a laptop, once and within an hour: it installs borgy from here, and has its commands go to this cluster.
// It runs no jobs: that is borgy machine add.
func RunClientAdd(ctx context.Context, args ClientAddArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	i, err := c.InviteClient(ctx, api.Invite{Name: args.Name, Address: args.Address, Listen: args.Listen, Port: args.Port})
	if err != nil {
		return err
	}
	fmt.Fprintf(cli.Stderr(ctx), "Run this on the machine before %s, as whoever will use it: they may then do all that you can here.\nIf it has borgy already: borgy context add %s %s --key %s --token %s\n\n", i.Expires.Local().Format("15:04"), i.Cluster, i.Address, i.Key, i.Token)
	_, err = fmt.Fprintln(cli.Stdout(ctx), i.Command)
	return err
}

// RunClientList lists the machines whose commands may go to this cluster.
func RunClientList(ctx context.Context) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	clients, err := c.Clients(ctx)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(cli.Stdout(ctx), 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tADDED\tKEY")
	for _, o := range clients {
		fmt.Fprintf(w, "%s\t%s\t%s\n", o.Name, o.Added.Local().Format("2006-01-02 15:04"), o.Key)
	}
	return w.Flush()
}

type ClientApproveArgs struct {
	// Name for the machine.
	//cli:arg
	//cli:required
	Name string

	// Its key, as borgy context add says there.
	//cli:arg
	//cli:required
	Key string
}

// RunClientApprove has a machine's commands go to this cluster.
func RunClientApprove(ctx context.Context, args ClientApproveArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	_, err = c.ApproveClient(ctx, api.ClientApprove{Name: args.Name, Key: args.Key})
	return err
}

type ClientRemoveArgs struct {
	//cli:arg
	//cli:required
	Name string
}

// RunClientRemove has this cluster take no more commands from a machine, and cuts those that go on: their jobs stay.
func RunClientRemove(ctx context.Context, args ClientRemoveArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	return c.RemoveClient(ctx, args.Name)
}
