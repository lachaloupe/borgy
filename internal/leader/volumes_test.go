package leader

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/borgy/internal/job"
	"github.com/lachaloupe/borgy/internal/runner"
	"github.com/lachaloupe/borgy/internal/store"
)

func TestGPUs(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.info.GPUs = []runner.GPU{{ID: "g1"}, {ID: "g2"}, {ID: "g3"}}
		l, end := lead(t, s, f)
		submit := func(gpu int) string {
			t.Helper()
			j, err := l.submit(t.Context(), job.Spec{Image: "i", CPU: 100, GPU: gpu})
			if err != nil {
				t.Fatal(err)
			}
			return j.ID
		}
		has := func(id string, gpus ...string) {
			t.Helper()
			if j := want(t, l, id, job.Running); !slices.Equal(j.Given.GPUs, gpus) {
				t.Errorf("got %v, want %v", j.Given.GPUs, gpus)
			}
		}
		a, b, waits, none := submit(1), submit(2), submit(2), submit(0)
		has(a, "g1")
		has(b, "g2", "g3")
		has(none)
		want(t, l, waits, job.Queued)
		if _, err := l.submit(t.Context(), job.Spec{Image: "i", CPU: 100, GPU: 4}); err == nil || !strings.Contains(err.Error(), "needs 4 GPUs, and this one has 3") {
			t.Errorf("got %v", err)
		}
		end()
		// The next leader knows whose they are.
		l, end = lead(t, s, f)
		defer end()
		if m := l.listMachines()[0]; m.FreeGPU != 0 {
			t.Errorf("%d are free", m.FreeGPU)
		}
		want(t, l, waits, job.Queued)
		f.set(b, runner.Status{Phase: runner.Ended})
		has(waits, "g2", "g3")
	})
}

func TestVolumes(t *testing.T) {
	check(t, func(t *testing.T, s *store.Store, f *fake) {
		f.info.Volumes = "/own"
		l, end := lead(t, s, f)
		own := l.machines[0].Name
		pi := newFake()
		join(t, l, "pi", pi, pi.info)
		for _, c := range []struct {
			name string
			add  api.VolumeAdd
			want string
		}{
			{"data", api.VolumeAdd{}, "/own/data"},
			{"data", api.VolumeAdd{}, "/own/data"},
			{"models", api.VolumeAdd{Machine: "pi", Dir: "/srv/models/"}, "/srv/models"},
			{"data", api.VolumeAdd{Dir: "/other"}, "has a volume data already, in /own/data"},
			{"old", api.VolumeAdd{Machine: "pi"}, "too old"},
			{"x", api.VolumeAdd{Machine: "none"}, "no machine none"},
			{"x", api.VolumeAdd{Dir: "a"}, "from the root"},
			{"X", api.VolumeAdd{}, "isn't a name"},
		} {
			v, err := l.addVolume(c.name, c.add)
			if err != nil && !strings.Contains(err.Error(), c.want) || err == nil && v.Dir != c.want {
				t.Errorf("%s: got %+v, %v, want %s", c.name, v, err, c.want)
			}
		}
		submit := func(volumes ...job.Volume) (job.Job, error) {
			return l.submit(t.Context(), job.Spec{Image: "i", CPU: 100, Volumes: volumes})
		}
		j, err := submit(job.Volume{Name: "models", At: "/m"}, job.Volume{Dir: "/etc", At: "/e"})
		if err == nil || !strings.Contains(err.Error(), "needs the volume models") {
			t.Errorf("a directory of the leader's machine, elsewhere: got %+v, %v", j, err)
		}
		if j, err = submit(job.Volume{Name: "models", At: "/m"}); err != nil {
			t.Fatal(err)
		}
		if j := want(t, l, j.ID, job.Running); j.Machine != "pi" || j.Given.Volumes["models"] != "/srv/models" {
			t.Errorf("got %+v", j)
		}
		if _, err := l.removeVolume("models", api.VolumeRemove{}); err == nil || !strings.Contains(err.Error(), "uses it") {
			t.Errorf("remove one that a job uses: got %v", err)
		}
		if _, err := l.addVolume("models", api.VolumeAdd{Dir: "/nfs"}); err != nil {
			t.Error(err)
		}
		if _, err := l.removeVolume("models", api.VolumeRemove{}); err == nil || !strings.Contains(err.Error(), "several") {
			t.Errorf("got %v", err)
		}
		if _, err := l.removeVolume("models", api.VolumeRemove{Machine: own}); err != nil {
			t.Error(err)
		}
		// One that waits may need it, unless another machine has it.
		job1, err := l.submit(t.Context(), job.Spec{Image: "i", CPU: f.info.CPU, Machine: own})
		if err != nil {
			t.Fatal(err)
		}
		want(t, l, job1.ID, job.Running)
		waits, err := l.submit(t.Context(), job.Spec{Image: "i", CPU: 100, Machine: own, Volumes: []job.Volume{{Name: "data", At: "/d"}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.removeVolume("data", api.VolumeRemove{}); err == nil || !strings.Contains(err.Error(), "waits for it") {
			t.Errorf("remove one that a job waits for: got %v", err)
		}
		// The other's is of no use to it.
		if _, err := l.addVolume("data", api.VolumeAdd{Machine: "pi", Dir: "/d"}); err != nil {
			t.Error(err)
		}
		if _, err := l.removeVolume("data", api.VolumeRemove{Machine: "pi"}); err != nil {
			t.Error(err)
		}
		if _, err := l.stop(t.Context(), waits.ID); err != nil {
			t.Error(err)
		}
		// Nothing changes if it can't be written.
		bad, err := store.Open(filepath.Join(t.TempDir(), "bad"))
		if err != nil {
			t.Fatal(err)
		}
		bad.Close()
		l.store = bad
		_, err1 := l.addVolume("more", api.VolumeAdd{})
		_, err2 := l.removeVolume("data", api.VolumeRemove{})
		_, err3 := l.setCapabilities("pi", api.Capabilities{Add: []string{"tv"}})
		l.store = s
		if err1 == nil || err2 == nil || err3 == nil || len(l.listVolumes()) != 2 || len(l.named("pi").Capabilities) != 0 {
			t.Errorf("got %v, %v, %v, %+v", err1, err2, err3, l.listVolumes())
		}
		end()
		l, end = lead(t, s, f)
		defer end()
		got := l.listVolumes()
		if want := []api.Volume{{Name: "data", Machine: own, Dir: "/own/data"}, {Name: "models", Machine: "pi", Dir: "/srv/models"}}; !slices.Equal(got, want) {
			t.Errorf("got %+v", got)
		}
	})
}
