package job

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"time"
)

// ServiceSpec is what a service asks for: a job that borgy keeps running.
type ServiceSpec struct {
	Name string `json:"name"`
	Job  Spec   `json:"job"`
	// Publish has ports of the leader's machine lead to the job's, wherever it runs.
	Publish []Publish `json:"publish,omitempty"`
	// Move lets it go to another machine while its own is offline: it may then run twice for a while.
	// Otherwise, it stays on the machine that it first ran on.
	Move bool `json:"move,omitempty"`
}

// Publish has a port lead to a job's.
type Publish struct {
	// Address is where to listen, or empty for all of the machine's addresses.
	Address string `json:"address,omitempty"`
	Port    int    `json:"port"`
	// To is the job's port.
	To int `json:"to"`
}

// Check says what is wrong with the spec, if anything.
func (s *ServiceSpec) Check() error {
	if !ValidName(s.Name) {
		return fmt.Errorf("%q isn't a name for a service", s.Name)
	}
	if s.Move && s.Job.Machine != "" {
		return errors.New("a service that can move can't name its machine")
	}
	for i, p := range s.Publish {
		if p.Port < 1 || p.Port > 65535 || p.To < 1 || p.To > 65535 {
			return fmt.Errorf("%d to %d aren't ports", p.Port, p.To)
		}
		if _, err := netip.ParseAddr(p.Address); err != nil && p.Address != "" {
			return fmt.Errorf("%q isn't an address to listen on, such as 127.0.0.1", p.Address)
		}
		for _, other := range s.Publish[:i] {
			if other.Address == p.Address && other.Port == p.Port {
				return fmt.Errorf("the port %d can't lead to two", p.Port)
			}
		}
	}
	return s.Job.Check()
}

// Service is a service and where it is at.
type Service struct {
	Account string      `json:"account"`
	Owner   string      `json:"owner"`
	Spec    ServiceSpec `json:"spec"`
	// Machine is the one that it stays on, once it ran.
	Machine string `json:"machine,omitempty"`
	// Stopped says that nobody wants it to run for now.
	Stopped bool      `json:"stopped,omitempty"`
	Created time.Time `json:"created,omitzero"`
}

// Next is what the service's next job asks for.
func (s *Service) Next() Spec {
	spec := s.Spec.Job
	if spec.Machine == "" {
		spec.Machine = s.Machine
	}
	return spec
}

// Wants says if j is as the service asks, so that nothing would change with another.
func (s *Service) Wants(j *Job) bool {
	want, is := s.Spec.Job, j.Spec
	switch {
	case j.Machine == "":
		// It waits for one still, which may not be the right one anymore.
		if s.Next().Machine != is.Machine {
			return false
		}
	case want.Machine != "" && want.Machine != j.Machine:
		return false
	}
	want.Machine, is.Machine = "", ""
	a, err1 := json.Marshal(want)
	b, err2 := json.Marshal(is)
	return err1 == nil && err2 == nil && string(a) == string(b)
}
