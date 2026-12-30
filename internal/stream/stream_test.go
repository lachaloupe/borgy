package stream

import (
	"bytes"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// sockets returns the two ends of a TCP connection.
func sockets(t *testing.T) (a, b *net.TCPConn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	d, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); d.Close() })
	return c.(*net.TCPConn), d.(*net.TCPConn)
}

// start splices a client and a target, and returns their other ends, and what is closed once it is over.
func start(t *testing.T, ctx context.Context) (client, target *net.TCPConn, over chan struct{}) {
	client, c := sockets(t)
	target, d := sockets(t)
	over = make(chan struct{})
	go func() {
		Splice(ctx, c, d)
		close(over)
	}()
	return client, target, over
}

func ends(t *testing.T, over chan struct{}) {
	t.Helper()
	select {
	case <-over:
	case <-time.After(linger / 2):
		t.Fatal("it goes on")
	}
}

func TestSplice(t *testing.T) {
	// The client ends its side first, and gets the answer.
	client, target, over := start(t, t.Context())
	io.WriteString(client, "question")
	client.CloseWrite()
	if got, err := io.ReadAll(target); string(got) != "question" || err != nil {
		t.Errorf("got %q, %v", got, err)
	}
	io.WriteString(target, "answer")
	target.Close()
	if got, err := io.ReadAll(client); string(got) != "answer" || err != nil {
		t.Errorf("got %q, %v", got, err)
	}
	client.Close()
	ends(t, over)

	// The target ends while the client still talks, which gets all of the answer.
	client, target, over = start(t, t.Context())
	go io.Copy(client, strings.NewReader(strings.Repeat("x", 10<<20)))
	want := bytes.Repeat([]byte("y"), 3<<20)
	go func() {
		target.Write(want)
		target.CloseWrite()
	}()
	if got, _ := io.ReadAll(client); !bytes.Equal(got, want) {
		t.Errorf("got %d bytes", len(got))
	}
	client.Close()
	ends(t, over)

	ctx, cancel := context.WithCancel(t.Context())
	client, _, over = start(t, ctx)
	cancel()
	if _, err := client.Read(make([]byte, 1)); err == nil {
		t.Error("the client's end is open")
	}
	ends(t, over)
}

// A client that doesn't end its side doesn't hold it for ever.
func TestLinger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, c := Pipe()
		target, d := Pipe()
		go func() {
			target.Close()
			io.Copy(io.Discard, client)
		}()
		start := time.Now()
		Splice(t.Context(), c, d)
		if took := time.Since(start); took != linger {
			t.Errorf("it took %v", took)
		}
	})
}
