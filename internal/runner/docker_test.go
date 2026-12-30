package runner

import (
	"bytes"
	"strings"
	"testing"
)

func TestFrames(t *testing.T) {
	in := "\x01\x00\x00\x00\x00\x00\x00\x03out\x02\x00\x00\x00\x00\x00\x00\x03err\x01\x00\x00\x00\x00\x00\x00\x04more"
	var out [2]string
	piece := func(stream int, p []byte) error {
		out[stream] += string(p)
		return nil
	}
	if err := frames(strings.NewReader(in), piece); err != nil || out != [2]string{"outmore", "err"} {
		t.Errorf("got %q, %v", out, err)
	}
	if err := frames(strings.NewReader("\x01\x00\x00\x00\xff\x00\x00\x00"), piece); err == nil {
		t.Error("no error for a piece that is too large")
	}
	if err := frames(strings.NewReader(in[:len(in)-1]), piece); err == nil {
		t.Error("no error for a piece that isn't whole")
	}
}

func TestSkipper(t *testing.T) {
	for skip := range int64(8) {
		var out bytes.Buffer
		s := &skipper{w: &out, skip: skip}
		for _, p := range []string{"ab", "", "cde", "f"} {
			if n, err := s.Write([]byte(p)); n != len(p) || err != nil {
				t.Fatalf("skip %d: wrote %d of %q, %v", skip, n, p, err)
			}
		}
		if want := "abcdef"[min(skip, 6):]; out.String() != want {
			t.Errorf("skip %d: got %q, want %q", skip, out.String(), want)
		}
	}
}

func TestDockerStatus(t *testing.T) {
	for want, s := range map[Phase]dockerState{
		Missing: {Status: "created"},
		Running: {Status: "running"},
		Ended:   {Status: "exited", ExitCode: 3},
	} {
		if got := s.status(); got.Phase != want || got.ExitCode != s.ExitCode {
			t.Errorf("%s: got %+v", s.Status, got)
		}
	}
	if got := (&dockerState{Status: "created", ExitCode: 127, Error: "why"}).status(); got.Phase != Ended || got.Error != "why" {
		t.Errorf("couldn't start: got %+v", got)
	}
}
