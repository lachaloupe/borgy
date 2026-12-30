package runner

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lachaloupe/borgy/internal/job"
)

func TestParseGPUs(t *testing.T) {
	got, err := parseGPUs("GPU-1a, NVIDIA GeForce RTX 4090, 24564\nGPU-2b, \"Odd, name\", [N/A]\n")
	want := []GPU{{"GPU-1a", "NVIDIA GeForce RTX 4090", 24564 << 20}, {"GPU-2b", "Odd, name", 0}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	if got, err := parseGPUs(""); err != nil || len(got) != 0 {
		t.Errorf("none: got %+v, %v", got, err)
	}
	for _, out := range []string{"No devices were found\n", ", x, 1\n"} {
		if got, err := parseGPUs(out); err == nil {
			t.Errorf("%q: got %+v", out, got)
		}
	}
}

func TestMount(t *testing.T) {
	given := map[string]string{"models": "/srv/a,b"}
	for want, v := range map[string]job.Volume{
		`type=bind,"source=/srv/a,b",target=/models,readonly`: {Name: "models", At: "/models", ReadOnly: true},
		`type=bind,source=/x y,target=/data`:                  {Dir: "/x y", At: "/data"},
	} {
		if got := mount(v, given); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestEnvironment(t *testing.T) {
	j := job.Job{ID: "a", Spec: job.Spec{Env: []string{"X=1"}}, Given: job.Given{GPUs: []string{"GPU-1", "GPU-2"}, Volumes: map[string]string{"big-data": "/srv"}}}
	got := environment([]string{"PATH=/bin", "SECRET=1"}, j)
	if want := []string{"PATH=/bin", "BORGY_JOB_ID=a", "CUDA_VISIBLE_DEVICES=GPU-1,GPU-2", "BORGY_VOLUME_BIG_DATA=/srv", "X=1"}; !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	// Only where there may be some does a job without any need to know.
	j.Given = job.Given{}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, want := range [][2][]string{
		{{"BORGY_JOB_ID=a", "X=1"}, {"BORGY_JOB_ID=a", "X=1"}},
		{{"BORGY_JOB_ID=a", "CUDA_VISIBLE_DEVICES=", "X=1"}, {"BORGY_JOB_ID=a", "NVIDIA_VISIBLE_DEVICES=void", "X=1"}},
	} {
		if got := environment(nil, j); !slices.Equal(got, want[0]) {
			t.Errorf("got %q, want %q", got, want[0])
		}
		if got := containerEnv(j); !slices.Equal(got, want[1]) {
			t.Errorf("a container got %q, want %q", got, want[1])
		}
		if err := os.WriteFile(filepath.Join(dir, "nvidia-smi"), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// A driver that is stuck, whose command nothing ends, doesn't hold borgy.
func TestStuckGPUs(t *testing.T) {
	defer func(d time.Duration) { askTime = d }(askTime)
	dir := t.TempDir()
	path := filepath.Join(dir, "nvidia-smi")
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho GPU-1, X, 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := gpus(t.Context()); err != nil || len(got) != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
	askTime = 50 * time.Millisecond
	asking <- struct{}{} // as one that never ends would
	if got, err := gpus(t.Context()); err == nil || !strings.Contains(err.Error(), "doesn't answer") {
		t.Errorf("got %+v, %v", got, err)
	}
	<-asking
	if err := os.WriteFile(path, []byte("#!/bin/sh\nsleep 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if got, err := gpus(t.Context()); err == nil || time.Since(began) > time.Second {
		t.Errorf("got %+v, %v after %s", got, err, time.Since(began))
	}
}
