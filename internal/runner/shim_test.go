package runner

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPipeFullDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stdout")
	o, err := newPipe(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip(err)
	}
	o.file.f.Close()
	o.file.f = full
	o.in.Write([]byte("lost"))
	o.start()
	if err := o.end(); err == nil || !strings.Contains(err.Error(), "output is lost") {
		t.Errorf("got %v", err)
	}
}

// All that the command wrote comes, even if the disk is slow, or another process still has the pipe.
func TestPipeSlowDisk(t *testing.T) {
	o, err := newPipe(filepath.Join(t.TempDir(), "stdout"), 0)
	if err != nil {
		t.Fatal(err)
	}
	disk, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	o.file.f.Close()
	o.file.f = w
	command, err := os.OpenFile("/dev/null", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Its end stays open, as with a process that left.
	command, o.in = o.in, command
	defer command.Close()
	o.start()
	const size = 3 * pipeSize
	if _, err := command.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	got := make(chan int)
	go func() {
		time.Sleep(2500 * time.Millisecond)
		data, _ := io.ReadAll(disk)
		got <- len(data)
	}()
	if err := o.end(); err != nil {
		t.Error(err)
	}
	if n := <-got; n != size {
		t.Errorf("got %d bytes of %d", n, size)
	}
}
