// Package job says what a job is.
package job

import (
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// Local is the owner of the jobs, and their account, where there are no users.
const Local = "local"

// Spec is what a job asks for.
type Spec struct {
	// Image is the container image the job runs in, or empty for a command on the machine itself.
	Image string `json:"image,omitempty"`
	// Command is the command and its arguments; with an image, it may be empty, for the image's own.
	Command []string `json:"command,omitempty"`
	// Env are variables, NAME=VALUE.
	Env []string `json:"env,omitempty"`
	// Dir is the working directory: by default, the image's own, or the home directory for a command.
	Dir string `json:"dir,omitempty"`
	// CPU is in thousandths of a CPU.
	CPU int64 `json:"cpu"`
	// Mem is in bytes, or 0 if the job doesn't say.
	Mem int64 `json:"mem,omitempty"`
	// Needs are capabilities that its machine must have.
	Needs []string `json:"needs,omitempty"`
	// Machine is the only one that may run it, by name.
	// A command that names none, and needs none in particular, runs on the leader's: it may only make sense there.
	Machine string `json:"machine,omitempty"`
	// Labels say what the job is for, such as the agent and the session that submit it: they mean nothing to borgy, and prove nothing.
	Labels map[string]string `json:"labels,omitempty"`
}

// Check says what is wrong with the spec, if anything.
func (s *Spec) Check() error {
	if s.Image == "" && len(s.Command) == 0 {
		return errors.New("a job needs a command or an image")
	}
	if strings.HasPrefix(s.Image, "-") {
		return fmt.Errorf("%q isn't an image", s.Image)
	}
	if len(s.Command) > 0 && s.Command[0] == "" {
		return errors.New("the command is empty")
	}
	if s.Dir != "" && !filepath.IsAbs(s.Dir) {
		return fmt.Errorf("the directory %q isn't a path from the root", s.Dir)
	}
	if s.CPU <= 0 {
		return errors.New("a job needs some CPU")
	}
	if s.Mem < 0 {
		return errors.New("a job can't need less than no memory")
	}
	for _, arg := range append(append([]string{s.Dir}, s.Command...), s.Env...) {
		if strings.ContainsRune(arg, 0) {
			return errors.New("a zero byte in the command, its variables or its directory")
		}
	}
	for _, v := range s.Env {
		name, value, ok := strings.Cut(v, "=")
		if !ok || name == "" || strings.HasPrefix(name, "#") || strings.ContainsAny(name, " \t\r\n") {
			return fmt.Errorf("%q isn't the name of a variable", name)
		}
		// Docker reads the variables from a file, one per line.
		if s.Image != "" && strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("the variable %s has several lines, which a job with an image can't have", name)
		}
	}
	for _, name := range append([]string{s.Machine}, s.Needs...) {
		if name != "" && !ValidName(name) {
			return fmt.Errorf("%q isn't the name of a machine or of a capability", name)
		}
	}
	for name, value := range s.Labels {
		if name == "" || strings.ContainsAny(name, "=, ") || strings.ContainsFunc(name+value, unicode.IsControl) {
			return fmt.Errorf("%q isn't a label", name+"="+value)
		}
	}
	return nil
}

// ValidName says if name may be a machine's or a capability's: lowercase letters, digits, dots, dashes and underscores.
func ValidName(name string) bool {
	return len(name) <= 63 && name != "" && strings.Trim(name[:1], "._-") != "" && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789._-") == ""
}

// Has says if the job has all of the labels, each NAME=VALUE, or NAME for any value.
func (s *Spec) Has(labels []string) bool {
	for _, label := range labels {
		name, want, exact := strings.Cut(label, "=")
		if value, ok := s.Labels[name]; !ok || exact && value != want {
			return false
		}
	}
	return true
}

// State is where a job is at.
type State string

// States, in order: a job ends in one of the last four.
const (
	Queued    State = "queued"
	Starting  State = "starting"
	Running   State = "running"
	Succeeded State = "succeeded"
	Failed    State = "failed"
	Stopped   State = "stopped"
	// Lost is for a job that nobody saw the end of, such as when its machine restarted.
	Lost State = "lost"
)

// Ended says that the job won't run anymore.
func (s State) Ended() bool {
	return s != Queued && s != Starting && s != Running
}

// Job is a job and what became of it.
type Job struct {
	ID      string `json:"id"`
	Account string `json:"account"`
	Owner   string `json:"owner"`
	Spec    Spec   `json:"spec"`
	State   State  `json:"state"`
	// Machine is where it runs, or ran, once that is decided.
	Machine string `json:"machine,omitempty"`
	// Stop says that someone asked to stop it.
	Stop bool `json:"stop,omitempty"`
	// ExitCode is the command's, or 128 and the number of the signal that ended it.
	ExitCode int `json:"exit_code"`
	// Error says why the job didn't run, or not to its end.
	Error   string    `json:"error,omitempty"`
	Created time.Time `json:"created,omitzero"`
	Started time.Time `json:"started,omitzero"`
	Ended   time.Time `json:"ended,omitzero"`
	// Remains says that its machine may have some of it left, such as its container, though it ended.
	Remains bool `json:"-"`
}

// NewID makes a job's ID: 8 letters and digits, none easy to take for another.
func NewID() string {
	const letters = "abcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, 8)
	rand.Read(b)
	for i := range b {
		b[i] = letters[b[i]%32]
	}
	return string(b)
}
