// Package stream has connections to what runs in a job: to a command in it, or to a port.
// The CLI, the leader and the job's machine pass the bytes on to each other.
package stream

import (
	"context"
	"errors"
	"io"
	"time"
)

// Conn is a connection whose two ways end apart.
type Conn interface {
	io.ReadWriteCloser
	// CloseWrite says to the other side that nothing more comes.
	CloseWrite() error
}

// ErrNoCloseWrite is CloseWrite's for a connection that only Close ends.
var ErrNoCloseWrite = errors.New("only closing it ends it")

// linger is how long a client has to end its side after the target ended: to close before that may lose the last bytes on their way to it.
const linger = 5 * time.Second

// Splice passes bytes between two connections, until the target ends, the client goes away, or ctx ends, and closes them.
// The client may end its side before, such as at the end of a command's input.
func Splice(ctx context.Context, client, target Conn) {
	defer client.Close()
	defer target.Close()
	defer context.AfterFunc(ctx, func() {
		client.Close()
		target.Close()
	})()
	input := make(chan struct{})
	go func() {
		defer close(input)
		if err := send(target, client); err != nil {
			target.Close()
		} else {
			target.CloseWrite()
		}
	}()
	io.Copy(client, target)
	target.Close()
	if client.CloseWrite() == nil {
		select {
		case <-input:
		case <-ctx.Done():
		case <-time.After(linger):
		}
	}
	client.Close()
	<-input
}

// send copies r to w, and returns r's error: if w takes no more, it reads the rest for nothing, as w may still have more to say.
func send(w io.Writer, r io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 && w != nil {
			if _, err := w.Write(buf[:n]); err != nil {
				w = nil
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
	}
}

type pipe struct {
	*io.PipeReader
	w *io.PipeWriter
}

// Pipe returns the two ends of a connection in memory.
func Pipe() (Conn, Conn) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	return &pipe{r1, w2}, &pipe{r2, w1}
}

func (p *pipe) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipe) CloseWrite() error           { return p.w.Close() }
func (p *pipe) Close() error                { return errors.Join(p.w.Close(), p.PipeReader.Close()) }

// Exec is a command to run in a job. The two sides then send each other some Input and Output, in JSON, one per line.
type Exec struct {
	// Command is the command and its arguments, or empty for a shell.
	Command []string `json:"command,omitempty"`
	// Terminal is the type of terminal to run it in, such as xterm, of Rows and Cols, or empty for none.
	Terminal string `json:"terminal,omitempty"`
	Rows     uint16 `json:"rows,omitempty"`
	Cols     uint16 `json:"cols,omitempty"`
}

// Input is some of what goes to the command: a connection that ends without End has the command end.
type Input struct {
	Stdin []byte `json:"stdin,omitempty"`
	End   bool   `json:"end,omitempty"`
	// Rows and Cols are the terminal's new size.
	Rows uint16 `json:"rows,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
}

// Output is some of what comes from the command: in a terminal, all of it is Stdout. Exit is the last.
type Output struct {
	Stdout []byte `json:"stdout,omitempty"`
	Stderr []byte `json:"stderr,omitempty"`
	// Exit is its exit code, or 128 and the number of the signal that ended it.
	Exit *int `json:"exit,omitempty"`
}
