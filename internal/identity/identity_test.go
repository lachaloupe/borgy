package identity

import (
	"crypto/tls"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, path string) *Identity {
	t.Helper()
	i, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	a, b, other := load(t, path), load(t, path), load(t, path+"2")
	if a.Key != b.Key || a.Key == other.Key || CheckKey(a.Key) != nil {
		t.Errorf("got %s, %s and %s", a.Key, b.Key, other.Key)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("got %v, %v", info.Mode(), err)
	}
	os.WriteFile(path, []byte("x"), 0o600)
	if _, err := Load(path); err == nil {
		t.Error("loaded nonsense")
	}
	for _, key := range []string{"", "SHA256:", "SHA256:abc", strings.TrimPrefix(a.Key, prefix), a.Key + "x"} {
		if CheckKey(key) == nil {
			t.Errorf("%q is a key", key)
		}
	}
}

// Each side knows the other by its key, and a client refuses another server.
func TestPeers(t *testing.T) {
	dir := t.TempDir()
	server, client := load(t, filepath.Join(dir, "a")), load(t, filepath.Join(dir, "b"))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for key, ok := range map[string]bool{server.Key: true, client.Key: false, "": false} {
		seen := make(chan string, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				seen <- err.Error()
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(10 * time.Second))
			s := tls.Server(c, server.Server())
			if err := s.Handshake(); err != nil {
				seen <- err.Error()
				return
			}
			state := s.ConnectionState()
			seen <- Peer(&state)
		}()
		c, err := tls.Dial("tcp", ln.Addr().String(), client.Client(key))
		if err == nil {
			c.Close()
		}
		if got := <-seen; (err == nil) != ok || (got == client.Key) != ok {
			t.Errorf("%q: got %v, and the server %s", key, err, got)
		}
	}
	if Peer(nil) != "" || Peer(&tls.ConnectionState{}) != "" {
		t.Error("nobody has a key")
	}
}
