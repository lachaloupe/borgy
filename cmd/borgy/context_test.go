package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/lachaloupe/cli"
)

func TestContexts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BORGY_CONTEXT", "")
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		_, err := CLI.Run(cli.WithStdout(t.Context(), &out), append([]string{"--home", home}, args...))
		return out.String(), err
	}
	want := func(current string, args ...string) {
		t.Helper()
		out, err := run(append(args, "context", "list")...)
		if err != nil || strings.Count(out, "*") != 1 || !strings.Contains(strings.Join(strings.Fields(out), " "), "* "+current+" ") {
			t.Errorf("want %s, got %s%v", current, out, err)
		}
	}
	fails := func(says string, args ...string) {
		t.Helper()
		if _, err := run(args...); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%q: got %v, want %s", args, err, says)
		}
	}
	want("local")
	c := Contexts{Contexts: []Context{{"work", "127.0.0.1:1", "SHA256:" + strings.Repeat("A", 43)}, {"home", "h:2017", "k"}}}
	if err := c.write(home); err != nil {
		t.Fatal(err)
	}
	want("local")
	if _, err := run("context", "switch", "work"); err != nil {
		t.Fatal(err)
	}
	want("work")
	want("home", "--context", "home")
	t.Setenv("BORGY_CONTEXT", "local")
	want("local")
	t.Setenv("BORGY_CONTEXT", "")
	fails("can't reach work", "job", "list")
	fails("there is no context x", "context", "switch", "x")
	fails("there is no context x", "--context", "x", "job", "list")
	fails("own cluster", "context", "remove", "local")
	key := "SHA256:" + strings.Repeat("B", 42) + "A"
	fails("is another cluster", "context", "add", "--key", key, "work", "127.0.0.1:1")
	fails("isn't a name", "context", "add", "--key", key, "local", "127.0.0.1:1")
	fails("isn't a key", "context", "add", "--key", "x", "new", "127.0.0.1:1")
	fails("can't reach new", "context", "add", "--key", key, "new", "127.0.0.1:1")
	want("work")
	if _, err := run("context", "remove", "work"); err != nil {
		t.Fatal(err)
	}
	want("local")
}
