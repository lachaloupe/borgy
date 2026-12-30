// Command borgy runs jobs on a virtual cluster of any machines.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/cli"
)

//go:generate go tool cligen

// BorgyArgs are the flags of every command.
type BorgyArgs struct {
	// Directory of the cluster on this machine: its state, and its jobs' output.
	//cli:default?=$BORGY_HOME
	//cli:default?=$XDG_DATA_HOME/borgy
	//cli:default=$HOME/.local/share/borgy
	Home string

	// Cluster that the command is for, as borgy context list shows them, or local for this machine's own: by default, the one that borgy context switch chose.
	//cli:default?=$BORGY_CONTEXT
	Context string
}

// Borgy runs jobs on a virtual cluster of any machines.
func Borgy(context.Context, BorgyArgs) error { return nil }

var CLI = cli.Command{
	Name:    "borgy",
	Help:    "Runs jobs on a virtual cluster of any machines.",
	Handler: Borgy,
	Commands: []*cli.Command{
		{Name: "job", Help: "Runs jobs, and shows them.", Commands: []*cli.Command{
			{Name: "run", Handler: RunJobRun},
			{Name: "submit", Handler: RunJobSubmit},
			{Name: "list", Handler: RunJobList},
			{Name: "logs", Handler: RunJobLogs},
			{Name: "stop", Handler: RunJobStop},
			{Name: "exec", Handler: RunJobExec},
			{Name: "port-forward", Handler: RunJobPortForward},
		}},
		{Name: "service", Help: "Keeps jobs running, under a name.", Commands: []*cli.Command{
			{Name: "run", Handler: RunServiceRun},
			{Name: "list", Handler: RunServiceList},
			{Name: "logs", Handler: RunServiceLogs},
			{Name: "stop", Handler: RunServiceStop},
			{Name: "start", Handler: RunServiceStart},
			{Name: "restart", Handler: RunServiceRestart},
			{Name: "remove", Handler: RunServiceRemove},
			{Name: "exec", Handler: RunServiceExec},
			{Name: "port-forward", Handler: RunServicePortForward},
		}},
		{Name: "machine", Help: "Adds machines that run jobs, and shows them.", Commands: []*cli.Command{
			{Name: "add", Handler: RunMachineAdd},
			{Name: "list", Handler: RunMachineList},
			{Name: "approve", Handler: RunMachineApprove},
			{Name: "capabilities", Handler: RunMachineCapabilities},
			{Name: "upgrade", Handler: RunMachineUpgrade},
			{Name: "pause", Handler: RunMachinePause},
			{Name: "resume", Handler: RunMachineResume},
			{Name: "remove", Handler: RunMachineRemove},
		}},
		{Name: "volume", Help: "Names directories of the machines, for jobs to use.", Commands: []*cli.Command{
			{Name: "add", Handler: RunVolumeAdd},
			{Name: "list", Handler: RunVolumeList},
			{Name: "remove", Handler: RunVolumeRemove},
		}},
		{Name: "client", Help: "Has other machines, such as a laptop, use this cluster without running its jobs.", Commands: []*cli.Command{
			{Name: "add", Handler: RunClientAdd},
			{Name: "list", Handler: RunClientList},
			{Name: "approve", Handler: RunClientApprove},
			{Name: "remove", Handler: RunClientRemove},
		}},
		{Name: "context", Help: "Chooses the cluster that commands go to.", Commands: []*cli.Command{
			{Name: "add", Handler: RunContextAdd},
			{Name: "list", Handler: RunContextList},
			{Name: "switch", Handler: RunContextSwitch},
			{Name: "remove", Handler: RunContextRemove},
		}},
		{Name: "join", Handler: RunJoin},
		{Name: "leave", Handler: RunLeave},
		{Name: "daemon", Help: "Runs borgy in the background, which the other commands start if it doesn't run.", Commands: []*cli.Command{
			{Name: "install", Handler: RunDaemonInstall},
			{Name: "uninstall", Handler: RunDaemonUninstall},
			{Name: "status", Handler: RunDaemonStatus},
			{Name: "logs", Handler: RunDaemonLogs},
			{Name: "run", Handler: RunDaemonRun},
			{Name: "stop", Handler: RunDaemonStop},
			{Name: "restart", Handler: RunDaemonRestart},
		}},
		{Name: "version", Handler: RunVersion},
	},
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == runner.ShimCommand {
		runner.Shim(os.Args[2:])
		return
	}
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
