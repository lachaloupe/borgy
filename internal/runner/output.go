package runner

import (
	"errors"
	"io"
	"io/fs"
	"os"

	"github.com/lachaloupe/borgy/internal/job"
)

// Output reads a job's output from its files, which whatever runs the job writes to.
type Output struct{ stdout, stderr tail }

// Output reads a job's output, but for the first bytes of each file.
func (d Dirs) Output(j job.Job, stdout, stderr int64) *Output {
	return &Output{tail{path: d.path(j, Stdout), offset: stdout}, tail{path: d.path(j, Stderr), offset: stderr}}
}

// Piece is some of a job's output.
type Piece struct {
	Stdout []byte `json:"stdout,omitempty"`
	Stderr []byte `json:"stderr,omitempty"`
}

// Read gives data what there is since the last time, some of each file in turn.
func (o *Output) Read(data func(Piece) error) error {
	for more := true; more; {
		more1, err := o.stdout.read(func(b []byte) error { return data(Piece{Stdout: b}) })
		if err != nil {
			return err
		}
		more2, err := o.stderr.read(func(b []byte) error { return data(Piece{Stderr: b}) })
		if err != nil {
			return err
		}
		more = more1 || more2
	}
	return nil
}

// Close closes the files.
func (o *Output) Close() {
	o.stdout.close()
	o.stderr.close()
}

// Append opens a job's files for more output.
func (d Dirs) Append(j job.Job) (files [2]*Appended, err error) {
	if err := d.make(j); err != nil {
		return files, err
	}
	for i, name := range []string{Stdout, Stderr} {
		if files[i], err = appendTo(d.path(j, name)); err != nil {
			if i > 0 {
				files[0].Close()
			}
			return files, err
		}
	}
	return files, nil
}

// Appended is one of a job's files, to add output to.
type Appended struct {
	f *os.File
	// Size is how much it had, and got.
	Size int64
}

func (a *Appended) Write(p []byte) (int, error) {
	n, err := a.f.Write(p)
	a.Size += int64(n)
	return n, err
}

func (a *Appended) Close() error { return a.f.Close() }

func appendTo(path string) (*Appended, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &Appended{f: f, Size: size}, nil
}

// tail reads a file that may not be there yet, and grows.
type tail struct {
	path   string
	offset int64
	f      *os.File
}

// read sends some of what there is, and says if there may be more.
func (t *tail) read(send func([]byte) error) (more bool, err error) {
	if t.f == nil {
		f, err := os.Open(t.path)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		t.f = f
	}
	buf := make([]byte, 32<<10)
	n, err := t.f.ReadAt(buf, t.offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	t.offset += int64(n)
	return true, send(buf[:n])
}

func (t *tail) close() {
	if t.f != nil {
		t.f.Close()
	}
}
