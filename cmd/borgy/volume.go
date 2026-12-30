package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/cli"
)

// volume reads NAME, NAME:PATH, DIR:PATH, or any of the last two and :ro. DIR is on this machine, unless elsewhere.
func volume(s string, elsewhere bool) (v job.Volume, err error) {
	parts := strings.Split(s, ":")
	if n := len(parts); n == 3 && parts[2] == "ro" {
		v.ReadOnly, parts = true, parts[:2]
	}
	if len(parts) > 2 {
		return v, fmt.Errorf("%q isn't a volume, such as models:/models, or ./src:/src:ro", s)
	}
	if len(parts) == 2 {
		v.At = parts[1]
	}
	if !strings.HasPrefix(parts[0], "/") && !strings.HasPrefix(parts[0], ".") {
		v.Name = parts[0]
		return v, nil
	}
	v.Dir = parts[0]
	if filepath.IsAbs(v.Dir) {
		return v, nil
	} else if elsewhere {
		return v, fmt.Errorf("%s may be another directory on another machine: say it from the root", v.Dir)
	}
	v.Dir, err = filepath.Abs(v.Dir)
	return v, err
}

type VolumeAddArgs struct {
	// Name for the volume.
	//cli:arg
	//cli:required
	Name string

	// Directory of the machine: by default, one that borgy makes.
	//cli:arg
	Dir string

	// Machine that has it, by name: by default, the leader's.
	On string
}

// RunVolumeAdd gives a name to a directory of a machine, for jobs to use it wherever it is.
// borgy copies nothing: several machines may have a volume of the same name, such as from a file server.
func RunVolumeAdd(ctx context.Context, args VolumeAddArgs) error {
	if args.Dir != "" && !filepath.IsAbs(args.Dir) {
		cluster, err := current(ctx)
		if err != nil {
			return err
		}
		if cluster != nil || args.On != "" {
			return fmt.Errorf("%s may be another directory on another machine: say it from the root", args.Dir)
		}
		if args.Dir, err = filepath.Abs(args.Dir); err != nil {
			return err
		}
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	v, err := c.AddVolume(ctx, args.Name, api.VolumeAdd{Machine: args.On, Dir: args.Dir})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(cli.Stdout(ctx), "%s is %s on %s\n", v.Name, printable(v.Dir), v.Machine)
	return err
}

// RunVolumeList lists the machines' volumes.
func RunVolumeList(ctx context.Context) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	volumes, err := c.Volumes(ctx)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(cli.Stdout(ctx), 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tMACHINE\tDIRECTORY")
	for _, v := range volumes {
		fmt.Fprintf(w, "%s\t%s\t%s\n", v.Name, v.Machine, printable(v.Dir))
	}
	return w.Flush()
}

type VolumeRemoveArgs struct {
	//cli:arg
	//cli:required
	Name string

	// Machine that has it, by name, if several do.
	On string
}

// RunVolumeRemove has borgy forget a volume: its files stay.
func RunVolumeRemove(ctx context.Context, args VolumeRemoveArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	v, err := c.RemoveVolume(ctx, args.Name, api.VolumeRemove{Machine: args.On})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(cli.Stdout(ctx), "its files stay in %s on %s\n", printable(v.Dir), v.Machine)
	return err
}
