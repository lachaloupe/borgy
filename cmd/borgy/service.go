package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/cli"
)

// ServiceRunArgs say what a service is. Most are those of JobArgs, which cligen can't embed.
type ServiceRunArgs struct {
	// Name for the service.
	//cli:arg
	Name string

	// Command to run, and its arguments: the flags after it are its own.
	//cli:rest
	Command []string

	// Port of the leader's machine that leads to the service's, wherever it runs: 8080 for the same, 80:8080 for its port 8080, or 127.0.0.1:80:8080 for this address only; by default, whoever reaches the machine reaches it.
	//cli:alias=p
	Publish []string

	// Let it go to another machine that could run it while its own is offline: it may then run twice for a while.
	Move bool

	// Container image to run, with Docker, instead of a command on the machine itself.
	//cli:alias=i
	Image string

	// Variables for it: NAME=VALUE, or NAME for the value it has here.
	//cli:alias=e
	Env []string

	// Directory to run it in: by default, this one, or the image's own, or the home directory for a command that may go to another machine.
	//cli:alias=w
	Dir string

	// CPUs it needs, such as 0.5 or 4: with an image, it can't use more.
	//cli:default=1
	CPU float64

	// Memory it needs, such as 512M or 4G: with an image, it can't use more.
	Mem Size

	// GPUs it needs, which no job then has: NVIDIA's only, for now.
	GPU int

	// Volume to use, as for borgy job run: NAME:PATH, DIR:PATH, or NAME for a command, with :ro at the end for a read-only one.
	//cli:alias=v
	Volume []string

	// Machine to run it on, by name: by default, it stays on the first that it runs on.
	On string

	// Capabilities that its machine must have, such as arm64, docker or tv: borgy machine list shows them.
	//cli:alias=n
	Need []string

	// Labels for its jobs, NAME=VALUE.
	//cli:alias=l
	Label []string

	// File that has all of it in JSON, instead of flags, as --dry-run writes it, or - for this command's input.
	//cli:alias=f
	File string

	// Only write it in JSON, for --file.
	DryRun bool
}

// publish reads PORT, PORT:TO or ADDRESS:PORT:TO.
func publish(s string) (job.Publish, error) {
	bad := fmt.Errorf("%q isn't a port to publish, such as 8080, 80:8080 or 127.0.0.1:80:8080", s)
	rest, last := "", s
	if i := strings.LastIndex(s, ":"); i >= 0 {
		rest, last = s[:i], s[i+1:]
	}
	to, err := strconv.Atoi(last)
	if err != nil {
		return job.Publish{}, bad
	}
	if rest == "" && last == s {
		return job.Publish{Port: to, To: to}, nil
	}
	p := job.Publish{To: to}
	if strings.Contains(rest, ":") {
		if p.Address, rest, err = net.SplitHostPort(rest); err != nil || p.Address == "" {
			return p, bad
		}
	}
	if p.Port, err = strconv.Atoi(rest); err != nil {
		return p, bad
	}
	return p, nil
}

func (args ServiceRunArgs) spec(ctx context.Context, remote bool) (job.ServiceSpec, error) {
	if args.File != "" {
		s := job.ServiceSpec{Job: job.Spec{CPU: defaultCPU}}
		if !only(args, ServiceRunArgs{CPU: defaultCPU / 1000, File: args.File, DryRun: args.DryRun}) {
			return s, errFile
		}
		if err := read(ctx, args.File, &s); err != nil {
			return s, err
		}
		return s, s.Check()
	}
	if args.Name == "" {
		return job.ServiceSpec{}, errors.New("a service needs a name, or a --file")
	}

	s := job.ServiceSpec{Name: args.Name, Move: args.Move}
	for _, text := range args.Publish {
		p, err := publish(text)
		if err != nil {
			return s, err
		}
		s.Publish = append(s.Publish, p)
	}
	var err error
	s.Job, err = JobArgs{
		Command: args.Command, Image: args.Image, Env: args.Env, Dir: args.Dir, CPU: args.CPU, Mem: args.Mem, GPU: args.GPU,
		Volume: args.Volume, On: args.On, Need: args.Need, Label: args.Label,
	}.spec(ctx, remote || args.Move)
	if err == nil {
		err = s.Check()
	}
	return s, err
}

// RunServiceRun has borgy keep a job running, under a name: when it ends, for whatever reason, another starts.
// Run it again to change the service: its job goes on if nothing changes for it.
func RunServiceRun(ctx context.Context, args ServiceRunArgs) error {
	cluster, err := current(ctx)
	if err != nil {
		return err
	}
	spec, err := args.spec(ctx, cluster != nil)
	if err != nil {
		return err
	}
	if args.DryRun {
		return write(cli.Stdout(ctx), spec)
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	s, err := c.RunService(ctx, spec)
	return say(ctx, s, err)
}

// say says how a service is doing.
func say(ctx context.Context, s api.Service, err error) error {
	if err == nil {
		_, err = fmt.Fprintln(cli.Stdout(ctx), s.Service.Spec.Name, serviceState(s))
	}
	return err
}

func serviceState(s api.Service) string {
	state := s.State
	if state == "restarting" && s.Job != nil {
		state += fmt.Sprintf(" (it %s, exit %d)", outcome(*s.Job), s.Job.ExitCode)
	}
	if s.Problem != "" {
		state += ": " + s.Problem
	}
	return state
}

// RunServiceList lists the services.
func RunServiceList(ctx context.Context) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	services, err := c.Services(ctx)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(cli.Stdout(ctx), 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tTIME\tMACHINE\tJOB\tPORTS\tIMAGE\tCOMMAND\tSTATE")
	now := time.Now()
	for _, s := range services {
		spec := s.Service.Spec
		id, ran, machine, ports := "-", "-", cmp.Or(spec.Job.Machine, s.Service.Machine, "-"), []string{}
		if s.Job != nil {
			id, ran, machine = s.Job.ID, duration(*s.Job, now), cmp.Or(s.Job.Machine, machine)
		}
		for _, p := range spec.Publish {
			ports = append(ports, published(p))
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", spec.Name, ran, machine, id, cmp.Or(strings.Join(ports, ","), "-"),
			cmp.Or(printable(spec.Job.Image), "-"), cmp.Or(commandLine(spec.Job.Command), "-"), printable(serviceState(s)))
	}
	return w.Flush()
}

// published is a port as --publish takes it.
func published(p job.Publish) string {
	s := strconv.Itoa(p.Port)
	if p.Address != "" {
		s = net.JoinHostPort(p.Address, s)
	}
	if p.To != p.Port || p.Address != "" {
		s += ":" + strconv.Itoa(p.To)
	}
	return s
}

type ServiceArgs struct {
	//cli:arg
	//cli:required
	Name string
}

func changeService(ctx context.Context, name, action string) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	s, err := c.ChangeService(ctx, name, action)
	if action == "remove" {
		return err
	}
	return say(ctx, s, err)
}

// RunServiceStop stops a service, until borgy service start, and waits for its job to end.
func RunServiceStop(ctx context.Context, args ServiceArgs) error {
	return changeService(ctx, args.Name, "stop")
}

// RunServiceStart starts a service that was stopped, or that waits before it restarts.
func RunServiceStart(ctx context.Context, args ServiceArgs) error {
	return changeService(ctx, args.Name, "start")
}

// RunServiceRestart ends a service's job, and has another start.
func RunServiceRestart(ctx context.Context, args ServiceArgs) error {
	return changeService(ctx, args.Name, "restart")
}

// RunServiceRemove stops a service, and forgets it: its volumes stay.
func RunServiceRemove(ctx context.Context, args ServiceArgs) error {
	return changeService(ctx, args.Name, "remove")
}

type ServiceLogsArgs struct {
	//cli:arg
	//cli:required
	Name string

	// Show what comes too, from one job to the next.
	//cli:alias=f
	Follow bool
}

// RunServiceLogs shows the output of a service's job, or of the last one.
func RunServiceLogs(ctx context.Context, args ServiceLogsArgs) error {
	c, id, err := serviceJob(ctx, args.Name)
	if err != nil {
		return err
	}
	if !args.Follow {
		_, err = logs(ctx, c, id, &api.Logs{})
		return err
	}
	for {
		next, err := followUntilNext(ctx, c, args.Name, id)
		if err != nil || next == "" {
			return err
		}
		id = next
	}
}

// followUntilNext shows the output of a service's job until another takes its place, and returns that one, or nothing if the service is stopped.
// The job may not end before: it stays if its machine is offline, and the service moved.
func followUntilNext(ctx context.Context, c *api.Client, name, id string) (string, error) {
	following, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := follow(following, c, id)
		if missing(err) {
			// Too many others ended since: it was forgotten.
			err = nil
		}
		ended <- err
	}()
	over := false
	for {
		wait := 2 * time.Second
		if over {
			wait = 300 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case err := <-ended:
			if err != nil {
				return "", err
			}
			ended, over = nil, true
		case <-time.After(wait):
		}
		s, err := c.Service(ctx, name)
		switch {
		case err != nil && final(err):
			if !missing(err) {
				return "", err
			}
			// Someone removed it: its job ends soon.
			if !over {
				err = <-ended
				return "", err
			}
			return "", nil
		case err != nil:
			// The leader ends, and another starts.
			continue
		case s.Job != nil && s.Job.ID != id:
			if over {
				return s.Job.ID, nil
			}
			j, err := c.Get(ctx, id)
			if err != nil && !final(err) {
				continue
			}
			if err == nil && !j.State.Ended() {
				// It is on a machine that is offline: nothing more comes.
				cancel()
				<-ended
				return s.Job.ID, nil
			}
			// The rest of its output is on its way, however slow.
			if err := <-ended; err != nil {
				return "", err
			}
			return s.Job.ID, nil
		case over && s.Service.Stopped:
			return "", nil
		}
	}
}

// missing says that the leader has no such thing.
func missing(err error) bool {
	e, ok := errors.AsType[api.Error](err)
	return ok && e.Status == http.StatusNotFound
}

// serviceJob returns the ID of a service's job.
func serviceJob(ctx context.Context, name string) (*api.Client, string, error) {
	c, err := connect(ctx)
	if err != nil {
		return nil, "", err
	}
	s, err := c.Service(ctx, name)
	if err == nil && s.Job == nil {
		err = errors.New("it has yet to start")
	}
	if err != nil {
		return nil, "", err
	}
	return c, s.Job.ID, nil
}

type ServiceExecArgs struct {
	//cli:arg
	//cli:required
	Name string

	// Command to run, and its arguments: a shell by default.
	//cli:rest
	Command []string
}

// RunServiceExec runs a command in a service's job, as borgy job exec does.
func RunServiceExec(ctx context.Context, args ServiceExecArgs) error {
	_, id, err := serviceJob(ctx, args.Name)
	if err != nil {
		return err
	}
	return RunJobExec(ctx, JobExecArgs{ID: id, Command: args.Command})
}

type ServicePortForwardArgs struct {
	//cli:arg
	//cli:required
	Name string

	// Ports of the service: 80 for the same here, 8080:80 for 8080 here, or :80 for any that is free here.
	//cli:arg
	//cli:required
	Ports []string
}

// RunServicePortForward has ports of this machine, which only it can reach, lead to a service's, until it is interrupted or the service's job ends.
func RunServicePortForward(ctx context.Context, args ServicePortForwardArgs) error {
	_, id, err := serviceJob(ctx, args.Name)
	if err != nil {
		return err
	}
	return RunJobPortForward(ctx, JobPortForwardArgs{ID: id, Ports: args.Ports})
}
