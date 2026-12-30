package runner

import (
	"io"
	"net"
	"testing"

	"github.com/lachaloupe/borgy/internal/job"
)

// A client that says all it has to at once still gets the answer.
func TestDial(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			io.Copy(c, c)
			c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	for range 20 {
		c, err := new(Command).Dial(t.Context(), job.Job{}, port)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(c, "hello")
		if err := c.CloseWrite(); err != nil {
			t.Error(err)
		}
		if got, err := io.ReadAll(c); string(got) != "hello" || err != nil {
			t.Errorf("got %q, %v", got, err)
		}
		c.Close()
	}
	ln.Close()
	if _, err := new(Command).Dial(t.Context(), job.Job{}, port); err == nil {
		t.Error("nothing listens")
	}
}
