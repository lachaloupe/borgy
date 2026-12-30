package leader

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
)

// listVolumes returns the machines' volumes, by name.
func (l *Leader) listVolumes() []api.Volume {
	l.mu.Lock()
	defer l.mu.Unlock()
	volumes := []api.Volume{}
	for _, m := range l.machines {
		for name, dir := range m.Volumes {
			volumes = append(volumes, api.Volume{Name: name, Machine: m.Name, Dir: dir})
		}
	}
	slices.SortStableFunc(volumes, func(a, b api.Volume) int { return cmp.Compare(a.Name, b.Name) })
	return volumes
}

// addVolume has a machine have a volume: borgy copies nothing, so that several may have the same, such as from a file server.
func (l *Leader) addVolume(name string, p api.VolumeAdd) (api.Volume, error) {
	if !job.ValidName(name) {
		return api.Volume{}, api.Refuse(fmt.Errorf("%q isn't a name for a volume", name))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	m := l.machines[0]
	if p.Machine != "" {
		if m = l.named(p.Machine); m == nil {
			return api.Volume{}, noMachine(p.Machine)
		}
	}
	dir := p.Dir
	switch {
	case dir != "" && !filepath.IsAbs(dir) || strings.ContainsAny(dir, "\x00\r\n"):
		return api.Volume{}, api.Refuse(fmt.Errorf("%q isn't a path from the root", dir))
	case dir == "" && m.Info.Volumes == "":
		return api.Volume{}, api.Refuse(fmt.Errorf("say which directory: borgy on %s is too old to make one", m.Name))
	case dir == "":
		dir = filepath.Join(m.Info.Volumes, name)
	}
	dir = filepath.Clean(dir)
	if old, ok := m.Volumes[name]; ok && old != dir {
		return api.Volume{}, api.Error{Status: http.StatusConflict, Message: fmt.Sprintf("%s has a volume %s already, in %s", m.Name, name, old)}
	}
	changed := m.Machine
	if changed.Volumes = maps.Clone(m.Volumes); changed.Volumes == nil {
		changed.Volumes = map[string]string{}
	}
	changed.Volumes[name] = dir
	if err := l.set(m, changed); err != nil {
		return api.Volume{}, err
	}
	l.schedule()
	return api.Volume{Name: name, Machine: m.Name, Dir: dir}, nil
}

// removeVolume has a machine have a volume no more, unless a job uses it there: its files stay.
func (l *Leader) removeVolume(name string, p api.VolumeRemove) (api.Volume, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var found []*machine
	for _, m := range l.machines {
		if _, ok := m.Volumes[name]; ok && (p.Machine == "" || p.Machine == m.Name) {
			found = append(found, m)
		}
	}
	switch len(found) {
	case 0:
		return api.Volume{}, api.Error{Status: http.StatusNotFound, Message: fmt.Sprintf("there is no volume %s", strings.TrimSuffix(name+" on "+p.Machine, " on "))}
	case 1:
	default:
		return api.Volume{}, api.Refuse(errors.New("several machines have it: say which"))
	}
	m := found[0]
	for _, e := range l.active {
		if _, uses := e.job.Given.Volumes[name]; uses && e.machine == m {
			return api.Volume{}, api.Error{Status: http.StatusConflict, Message: fmt.Sprintf("job %s uses it", e.job.ID)}
		}
	}
	needs := func(s *job.Spec) bool {
		return slices.ContainsFunc(s.Volumes, func(v job.Volume) bool { return v.Name == name })
	}
	for _, e := range l.queue {
		s := &e.job.Spec
		if needs(s) && m.may(s) && !slices.ContainsFunc(l.machines, func(o *machine) bool {
			return o != m && (s.Machine == "" || s.Machine == o.Name) && o.refuses(s) == ""
		}) {
			return api.Volume{}, api.Error{Status: http.StatusConflict, Message: fmt.Sprintf("job %s waits for it", e.job.ID)}
		}
	}
	for _, s := range l.services {
		if s.on(m) && needs(&s.Spec.Job) {
			return api.Volume{}, api.Error{Status: http.StatusConflict, Message: fmt.Sprintf("the service %s uses it", s.Spec.Name)}
		}
	}
	v := api.Volume{Name: name, Machine: m.Name, Dir: m.Volumes[name]}
	changed := m.Machine
	changed.Volumes = maps.Clone(m.Volumes)
	delete(changed.Volumes, name)
	if err := l.set(m, changed); err != nil {
		return api.Volume{}, err
	}
	return v, nil
}
