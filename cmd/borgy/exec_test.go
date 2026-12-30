package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/lachaloupe/cli"
)

func TestPorts(t *testing.T) {
	for s, want := range map[string][2]int{"80": {80, 80}, "8080:80": {8080, 80}, ":80": {0, 80}} {
		if here, there, err := ports(s); err != nil || here != want[0] || there != want[1] {
			t.Errorf("%s: got %d, %d, %v", s, here, there, err)
		}
	}
	for _, s := range []string{"", ":", "80:", "0", "x", "1:2:3", "-1:80", "80:65536", "65536:80"} {
		if _, _, err := ports(s); err == nil {
			t.Errorf("took %q", s)
		}
	}
}

func TestShow(t *testing.T) {
	var out, problems bytes.Buffer
	ctx := cli.WithStderr(cli.WithStdout(t.Context(), &out), &problems)
	code, err := show(ctx, strings.NewReader(`{"stdout":"b3V0"}{"stderr":"ZXJy"}{"exit":3}`))
	if code != 3 || err != nil || out.String() != "out" || problems.String() != "err" {
		t.Errorf("got %d, %v, %q, %q", code, err, &out, &problems)
	}
	for _, s := range []string{"", `{"stdout":"b3V0"}`, `{"st`} {
		if _, err := show(ctx, strings.NewReader(s)); err == nil {
			t.Errorf("%q has an end", s)
		}
	}
}
