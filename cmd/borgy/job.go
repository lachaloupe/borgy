package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/cli"
)

// exit ends borgy with a job's exit code.
var exit = os.Exit

// JobArgs say what a job is.
type JobArgs struct {
	// Command to run, and its arguments: the flags after it are its own.
	//cli:rest
	Command []string

	// Container image to run the command in, with Docker, instead of on the machine itself; without a command, it runs the image's own.
	//cli:alias=i
	Image string

	// Variables for the command: NAME=VALUE, or NAME for the value it has here.
	//cli:alias=e
	Env []string

	// Directory to run the command in: by default, this one, or the image's own, or the home directory for a command that may go to another machine, as --on, --need, --everywhere or another context has it.
	//cli:alias=w
	Dir string

	// CPUs it needs, such as 0.5 or 4: it waits for them, and with an image can't use more.
	//cli:default=1
	CPU float64

	// Memory it needs, such as 512M or 4G: it waits for it, and with an image can't use more.
	Mem Size

	// GPUs it needs, which no other job then has: NVIDIA's only, for now.
	GPU int

	// Volume to use: NAME:PATH has the one that borgy volume list shows be PATH in the container, and DIR:PATH a directory of the machine, such as .:/src; with :ro at the end, it is read-only. A command only takes NAME, and has its directory in $BORGY_VOLUME_NAME.
	//cli:alias=v
	Volume []string

	// Machine to run it on, by name: it waits for that one.
	On string

	// Capabilities that its machine must have, such as arm64, docker or tv: borgy machine list shows them.
	//cli:alias=n
	Need []string

	// Run it on every machine that could, one job for each: with borgy job submit only.
	Everywhere bool

	// Labels that say what it is for, NAME=VALUE, such as agent=claude: borgy job list shows them, and finds jobs by them.
	//cli:alias=l
	Label []string

	// File that has all of it in JSON, instead of flags, as --dry-run writes it, or - for this command's input.
	//cli:alias=f
	File string

	// Only write it in JSON, for --file.
	DryRun bool
}

// spec is the job, for this machine's own cluster or for another, remote.
func (args JobArgs) spec(ctx context.Context, remote bool) (job.Spec, error) {
	if args.File != "" {
		s := job.Spec{CPU: defaultCPU}
		if !only(args, JobArgs{CPU: defaultCPU / 1000, File: args.File, DryRun: args.DryRun, Everywhere: args.Everywhere}) {
			return s, errFile
		}
		if err := read(ctx, args.File, &s); err != nil {
			return s, err
		}
		return s, s.Check()
	}

	s := job.Spec{Image: args.Image, Command: args.Command, Dir: args.Dir, CPU: int64(args.CPU*1000 + 0.5), Mem: int64(args.Mem), GPU: args.GPU, Machine: args.On, Needs: args.Need}
	elsewhere := remote || args.On != "" || len(args.Need) > 0 || args.Everywhere
	switch {
	case s.Image != "":
	case elsewhere && s.Dir != "" && !filepath.IsAbs(s.Dir):
		return s, fmt.Errorf("%s may be another directory on another machine: say it from the root", s.Dir)
	case !elsewhere:
		dir, err := filepath.Abs(s.Dir)
		if err != nil {
			return s, err
		}
		s.Dir = dir
	}
	for _, text := range args.Volume {
		v, err := volume(text, elsewhere)
		if err != nil {
			return s, err
		}
		s.Volumes = append(s.Volumes, v)
	}
	for _, v := range args.Env {
		if !strings.Contains(v, "=") {
			value, ok := os.LookupEnv(v)
			if !ok {
				return s, fmt.Errorf("the variable %s isn't set here", v)
			}
			v += "=" + value
		}
		s.Env = append(s.Env, v)
	}
	for _, label := range args.Label {
		name, value, ok := strings.Cut(label, "=")
		if _, twice := s.Labels[name]; !ok || twice {
			return s, fmt.Errorf("the label %q isn't NAME=VALUE, or comes twice", label)
		}
		if s.Labels == nil {
			s.Labels = map[string]string{}
		}
		s.Labels[name] = value
	}
	return s, s.Check()
}

// defaultCPU is what --cpu is by default, in thousandths.
const defaultCPU = 1000

// prepare returns the job, and the cluster that it goes to, or none for --dry-run, which only writes the job.
func (args JobArgs) prepare(ctx context.Context) (job.Spec, *api.Client, error) {
	cluster, err := current(ctx)
	if err != nil {
		return job.Spec{}, nil, err
	}
	spec, err := args.spec(ctx, cluster != nil)
	if err != nil {
		return spec, nil, err
	}
	if args.DryRun {
		return spec, nil, write(cli.Stdout(ctx), spec)
	}
	c, err := connect(ctx)
	return spec, c, err
}

func submit(ctx context.Context, args JobArgs) (*api.Client, job.Job, error) {
	var j job.Job
	spec, c, err := args.prepare(ctx)
	if err != nil || c == nil {
		return nil, j, err
	}
	j, err = c.Submit(ctx, spec)
	return c, j, err
}

// RunJobRun runs a job, shows its output, and ends with its exit code.
// The job goes on if borgy is interrupted.
func RunJobRun(ctx context.Context, args JobArgs) error {
	if args.Everywhere {
		return errors.New("only borgy job submit takes --everywhere")
	}
	c, j, err := submit(ctx, args)
	if err != nil || c == nil {
		return err
	}
	stderr := cli.Stderr(ctx)
	if j.State == job.Queued {
		fmt.Fprintf(stderr, "borgy: job %s waits for a machine: see borgy machine list\n", j.ID)
	}
	id := j.ID
	j, err = follow(ctx, c, id)
	if ctx.Err() != nil {
		fmt.Fprintf(stderr, "borgy: job %s goes on: see it with borgy job logs --follow %s, or stop it with borgy job stop %s\n", id, id, id)
		exit(130)
		return nil
	} else if err != nil {
		return fmt.Errorf("job %s: %w", id, err)
	}
	if j.State != job.Succeeded {
		if j.State != job.Failed || j.Error != "" {
			fmt.Fprintf(stderr, "borgy: job %s %s\n", id, outcome(j))
		}
		exit(max(j.ExitCode, 1))
	}
	return nil
}

func outcome(j job.Job) string {
	if j.Error != "" {
		return string(j.State) + ": " + j.Error
	}
	return string(j.State)
}

// follow shows a job's output until it ends, from another leader if the first ends meanwhile.
func follow(ctx context.Context, c *api.Client, id string) (job.Job, error) {
	p := api.Logs{Follow: true}
	for {
		j, err := logs(ctx, c, id, &p)
		if err == nil || ctx.Err() != nil {
			return j, err
		}
		if final(err) {
			return j, err
		}
	}
}

// final says that to ask again is of no use, unlike when the leader ends.
func final(err error) bool {
	_, refused := errors.AsType[api.Error](err)
	_, none := errors.AsType[leaderError](err)
	_, output := errors.AsType[outputError](err)
	return refused || none || output
}

// outputError is a write to this command's own output that fails.
type outputError struct{ error }

// logs shows a job's output, and counts it in p.
func logs(ctx context.Context, c *api.Client, id string, p *api.Logs) (job.Job, error) {
	return c.Logs(ctx, id, *p, func(o api.Output) error {
		if gone := o.StdoutGone + o.StderrGone; gone > 0 {
			fmt.Fprintf(cli.Stderr(ctx), "borgy: %s of older output is gone\n", Size(gone))
			p.Stdout += o.StdoutGone
			p.Stderr += o.StderrGone
		}
		if _, err := cli.Stdout(ctx).Write(o.Stdout); err != nil {
			return outputError{err}
		}
		if _, err := cli.Stderr(ctx).Write(o.Stderr); err != nil {
			return outputError{err}
		}
		p.Stdout += int64(len(o.Stdout))
		p.Stderr += int64(len(o.Stderr))
		return nil
	})
}

// RunJobSubmit submits a job, and prints its ID, or with --everywhere, that of each job and its machine.
func RunJobSubmit(ctx context.Context, args JobArgs) error {
	if args.Everywhere {
		spec, c, err := args.prepare(ctx)
		if err != nil || c == nil {
			return err
		}
		jobs, err := c.SubmitEverywhere(ctx, spec)
		for _, j := range jobs {
			fmt.Fprintln(cli.Stdout(ctx), j.ID, j.Spec.Machine)
		}
		return err
	}
	c, j, err := submit(ctx, args)
	if err != nil || c == nil {
		return err
	}
	_, err = fmt.Fprintln(cli.Stdout(ctx), j.ID)
	return err
}

type JobListArgs struct {
	// Show the jobs that ended too.
	//cli:alias=a
	All bool

	// Show only the jobs with these labels: NAME=VALUE, or NAME for any value.
	//cli:alias=l
	Label []string
}

// RunJobList lists the jobs that run or wait.
func RunJobList(ctx context.Context, args JobListArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	jobs, err := c.List(ctx, args.All, args.Label)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(cli.Stdout(ctx), 0, 0, 2, ' ', 0)
	// Not everyone has services.
	services := slices.ContainsFunc(jobs, func(j job.Job) bool { return j.Service != "" })
	service := func(name string) string {
		if !services {
			return ""
		}
		return "\t" + cmp.Or(name, "-")
	}
	fmt.Fprintf(w, "ID\tSTATE\tEXIT\tTIME\tCPU\tMEM\tMACHINE%s\tLABELS\tIMAGE\tCOMMAND\n", service("SERVICE"))
	for _, j := range jobs {
		code, mem, labels, image := "-", "-", "-", "-"
		if j.State.Ended() && j.State != job.Lost {
			code = strconv.Itoa(j.ExitCode)
		}
		if j.Spec.Mem > 0 {
			mem = Size(j.Spec.Mem).String()
		}
		if len(j.Spec.Labels) > 0 {
			labels = labelList(j.Spec.Labels)
		}
		if j.Spec.Image != "" {
			image = printable(j.Spec.Image)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%g\t%s\t%s%s\t%s\t%s\t%s\n", j.ID, j.State, code, duration(j, time.Now()), float64(j.Spec.CPU)/1000, mem, cmp.Or(j.Machine, j.Spec.Machine, "-"), service(j.Service), labels, image, commandLine(j.Spec.Command))
	}
	return w.Flush()
}

// labelList is labels on one line, by name.
func labelList(labels map[string]string) string {
	var list []string
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		list = append(list, printable(name+"="+labels[name]))
	}
	return strings.Join(list, ",")
}

// duration is how long a job has run, or ran.
func duration(j job.Job, now time.Time) string {
	if j.Started.IsZero() {
		return "-"
	}
	if !j.Ended.IsZero() {
		now = j.Ended
	}
	return max(now.Sub(j.Started), 0).Round(time.Second).String()
}

// commandLine is a command on one line, of 60 characters at most.
func commandLine(command []string) string {
	var words []string
	for _, word := range command {
		if q := strconv.Quote(word); word == "" || strings.Contains(word, " ") || q != `"`+word+`"` {
			word = q
		}
		words = append(words, word)
	}
	line := []rune(strings.Join(words, " "))
	if len(line) > 60 {
		line = append(line[:59], '…')
	}
	return string(line)
}

// printable quotes what a terminal shouldn't get as it is.
func printable(s string) string { return strings.Trim(strconv.Quote(s), `"`) }

type JobLogsArgs struct {
	// Job, by its ID or the start of it.
	//cli:arg
	//cli:required
	ID string

	// Show what comes too, until the job ends.
	//cli:alias=f
	Follow bool
}

// RunJobLogs shows a job's output.
func RunJobLogs(ctx context.Context, args JobLogsArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	if args.Follow {
		_, err = follow(ctx, c, args.ID)
		return err
	}
	_, err = logs(ctx, c, args.ID, &api.Logs{})
	return err
}

type JobStopArgs struct {
	// Jobs, by their IDs or the start of them.
	//cli:arg
	//cli:required
	IDs []string
}

// RunJobStop stops jobs, and waits for them to end: one that doesn't within 10 seconds is killed.
func RunJobStop(ctx context.Context, args JobStopArgs) error {
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range args.IDs {
		j, err := c.Stop(ctx, id)
		if err != nil {
			errs = append(errs, err)
			if _, ok := errors.AsType[api.Error](err); !ok {
				break
			}
			continue
		}
		fmt.Fprintln(cli.Stdout(ctx), j.ID, outcome(j))
	}
	return errors.Join(errs...)
}
