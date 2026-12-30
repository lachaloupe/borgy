package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ShimCommand is the argument that has borgy be a shim, with the job's directory and the umask of its command.
const ShimCommand = "_shim"

// The files that a shim and the leader share in a job's directory, with Stdout and Stderr.
const (
	shimSpec    = "shim.json" // what to run, a shimJob
	shimLock    = "lock"      // locked as long as the shim lives
	shimStarted = "started"   // made before the command starts, so that it never runs twice
	shimExit    = "exit"      // how the command ended, a shimResult
)

type shimJob struct {
	Command []string `json:"command"`
	Env     []string `json:"env"`
	Dir     string   `json:"dir"`
	// Keep is how much of its output to keep, or 0 for all.
	Keep int64 `json:"keep,omitempty"`
}

type shimResult struct {
	Code  int    `json:"code"`
	Error string `json:"error,omitempty"`
	// Started is the zero time if the command couldn't start.
	Started time.Time `json:"started,omitzero"`
	Ended   time.Time `json:"ended"`
}

// Shim runs a job's command, and writes how it ended: it is the main of the process that a job has for itself, and that outlives the leader.
// It closes the file 3 once the command runs, or ended, after writing there why it can't, if so.
func Shim(args []string) {
	syscall.CloseOnExec(3)
	ready := os.NewFile(3, "ready")
	if err := shim(args, ready); err != nil {
		ready.WriteString(err.Error())
		os.Exit(1)
	}
}

func shim(args []string, ready *os.File) error {
	if len(args) != 2 {
		return errors.New("a shim takes a directory and a umask")
	}
	dir := args[0]
	umask, err := strconv.ParseUint(args[1], 8, 32)
	if err != nil {
		return err
	}
	lock, err := Lock(filepath.Join(dir, shimLock))
	if errors.Is(err, ErrLocked) {
		return nil
	} else if err != nil {
		return err
	}
	defer lock.Close()

	var j shimJob
	data, err := os.ReadFile(filepath.Join(dir, shimSpec))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &j); err != nil {
		return err
	}
	var outputs [2]*pipe
	for i, name := range []string{Stdout, Stderr} {
		if outputs[i], err = newPipe(filepath.Join(dir, name), j.Keep); err != nil {
			return err
		}
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)

	started, err := os.OpenFile(filepath.Join(dir, shimStarted), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	} else if err != nil {
		return err
	}
	started.Close()

	// The command is looked for in the job's PATH.
	for _, v := range j.Env {
		if path, ok := strings.CutPrefix(v, "PATH="); ok {
			os.Setenv("PATH", path)
		}
	}
	cmd := exec.Command(j.Command[0], j.Command[1:]...)
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = j.Env, j.Dir, outputs[0].in, outputs[1].in
	// Its process group has the processes that it starts too, for a signal to all.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	old := syscall.Umask(int(umask))
	err = cmd.Start()
	syscall.Umask(old)
	if err != nil {
		code := 126
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			code = 127
		}
		return writeResult(dir, shimResult{Code: code, Error: err.Error(), Ended: time.Now()})
	}
	began := time.Now()
	ready.Close()
	for _, o := range outputs {
		o.start()
	}

	ended := make(chan struct{})
	go func() {
		cmd.Wait()
		close(ended)
	}()
	var kill <-chan time.Time
	for running := true; running; {
		select {
		case <-ended:
			running = false
		case <-stop:
			syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			if kill == nil {
				kill = time.After(Grace)
			}
		case <-kill:
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	// What the command left running ends with it, as in a container.
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	r := shimResult{Code: exitCode(cmd.ProcessState), Started: began, Ended: time.Now()}
	for _, o := range outputs {
		// The job fails: nobody should take what is left for all of it.
		if err := o.end(); err != nil {
			r.Error = err.Error()
		}
	}
	return writeResult(dir, r)
}

// pipe copies what the command writes to its file: were it to write there itself, >/dev/stdout would empty the file.
type pipe struct {
	file *Appended
	// in is the command's end, and out the shim's.
	in, out *os.File
	done    chan struct{}
	// read is how much came, and lost the first error of the file.
	read int64
	lost error
}

func newPipe(path string, keep int64) (*pipe, error) {
	file, err := appendTo(path, keep)
	if err != nil {
		return nil, err
	}
	out, in, err := os.Pipe()
	if err != nil {
		file.Close()
		return nil, err
	}
	return &pipe{file: file, in: in, out: out, done: make(chan struct{})}, nil
}

// start copies, once the command has its end.
func (o *pipe) start() {
	o.in.Close()
	go func() {
		defer close(o.done)
		buf := make([]byte, pipeSize)
		for o.copy(buf) == nil {
		}
		// Time may have run out while the disk was slow: what the command wrote before it ended is still there.
		for left := pipeSize; left > 0; {
			o.out.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			before := o.read
			if o.copy(buf[:left]) != nil {
				return
			}
			left -= int(o.read - before)
		}
	}()
}

// pipeSize is as much as a pipe has.
const pipeSize = 64 << 10

// copy copies some, and returns an error if no more comes.
// What the disk doesn't take is lost, rather than have the command wait.
func (o *pipe) copy(buf []byte) error {
	n, err := o.out.Read(buf)
	o.read += int64(n)
	if _, err := o.file.Write(buf[:n]); err != nil && o.lost == nil {
		o.lost = err
	}
	return err
}

// end waits for the rest, but not for a process that left the command's group, and may still have the pipe.
// It returns an error if some of the output was lost.
func (o *pipe) end() error {
	o.out.SetReadDeadline(time.Now().Add(2 * time.Second))
	<-o.done
	o.file.Close()
	if o.lost != nil {
		return fmt.Errorf("some of its output is lost: %w", o.lost)
	}
	return nil
}

func writeResult(dir string, r shimResult) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, shimExit), data)
}
