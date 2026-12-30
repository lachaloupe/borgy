package main

import (
	"path/filepath"
	"testing"

	"github.com/lachaloupe/borgy/internal/job"
)

func TestVolume(t *testing.T) {
	src, err := filepath.Abs("src")
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]job.Volume{
		"models":            {Name: "models"},
		"models:/m":         {Name: "models", At: "/m"},
		"models:/m:ro":      {Name: "models", At: "/m", ReadOnly: true},
		"/srv/x:/x":         {Dir: "/srv/x", At: "/x"},
		"./src:/src":        {Dir: src, At: "/src"},
		".:/src:ro":         {Dir: filepath.Dir(src), At: "/src", ReadOnly: true},
		"src/not/a/name:/x": {Name: "src/not/a/name", At: "/x"}, // which the job's check refuses
	} {
		if got, err := volume(text, false); err != nil || got != want {
			t.Errorf("%s: got %+v, %v", text, got, err)
		}
	}
	for _, text := range []string{"a:/b:rw", "a:/b:/c:ro"} {
		if got, err := volume(text, false); err == nil {
			t.Errorf("%s: got %+v", text, got)
		}
	}
	if _, err := volume("./src:/src", true); err == nil {
		t.Error("a relative directory elsewhere")
	}
}
