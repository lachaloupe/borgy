package main

import (
	"testing"
	"time"

	"github.com/lachaloupe/borgy/internal/job"
)

func TestSize(t *testing.T) {
	for text, want := range map[string]Size{"0": 0, "512": 512, "512M": 512 << 20, "1.5g": 3 << 29, "4GiB": 4 << 30, "2kb": 2048, "1T": 1 << 40} {
		var s Size
		if err := s.UnmarshalText([]byte(text)); err != nil || s != want {
			t.Errorf("%q: got %d, %v, want %d", text, s, err, want)
		}
	}
	for _, text := range []string{"", "M", "-1", "nan", "inf", "1e30", "9999999T", "1X"} {
		var s Size
		if err := s.UnmarshalText([]byte(text)); err == nil {
			t.Errorf("%q: got %d", text, s)
		}
	}
	for s, want := range map[Size]string{0: "0", 1023: "1023", 512 << 20: "512M", 3 << 29: "1.5G", 5 << 50: "5120T"} {
		if got := s.String(); got != want {
			t.Errorf("%d: got %s, want %s", int64(s), got, want)
		}
	}
}

func TestCommandLine(t *testing.T) {
	for want, command := range map[string][]string{
		"":                  nil,
		`sh -c "a b" ""`:    {"sh", "-c", "a b", ""},
		`echo "\x1b[31m\n"`: {"echo", "\x1b[31m\n"},
		"0123456789012345678901234567890123456789012345678901234567é…": {"0123456789012345678901234567890123456789012345678901234567éàè"},
	} {
		if got := commandLine(command); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestDuration(t *testing.T) {
	now := time.Now()
	for want, j := range map[string]job.Job{
		"-":    {},
		"1m5s": {Started: now.Add(-65 * time.Second)},
		"3s":   {Started: now.Add(-time.Hour), Ended: now.Add(-time.Hour + 3*time.Second)},
	} {
		if got := duration(j, now); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}
