// Command borgy runs jobs on a virtual cluster of any machines.
package main

import (
	"context"
	"fmt"

	"github.com/lachaloupe/cli"
)

//go:generate go tool cligen

var CLI = cli.Command{
	Help: "Runs jobs on a virtual cluster of any machines.",
	Commands: []*cli.Command{
		{Name: "version", Handler: RunVersion},
	},
}

func main() {
	CLI.Main()
}

// RunVersion prints borgy's version.
func RunVersion(ctx context.Context) error {
	v := cli.Version
	if v == "" {
		v = "devel"
	}
	_, err := fmt.Fprintln(cli.Stdout(ctx), v)
	return err
}
