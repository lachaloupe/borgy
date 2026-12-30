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
	return &Output{tail{path: d.path(j, Stdout), offset: stdout, trimmed: keep(j) > 0}, tail{path: d.path(j, Stderr), offset: stderr, trimmed: keep(j) > 0}}
}

// Piece is some of a job's output.
type Piece struct {
	Stdout []byte `json:"stdout,omitempty"`
	Stderr []byte `json:"stderr,omitempty"`
	// StdoutGone and StderrGone are how many bytes before are gone, as a service's oldest output goes.
	StdoutGone int64 `json:"stdout_gone,omitempty"`
	StderrGone int64 `json:"stderr_gone,omitempty"`
}

// Read gives data what there is since the last time, some of each file in turn.
func (o *Output) Read(data func(Piece) error) error {
	for more := true; more; {
		more1, err := o.stdout.read(func(b []byte, gone int64) error { return data(Piece{Stdout: b, StdoutGone: gone}) })
		if err != nil {
			return err
		}
		more2, err := o.stderr.read(func(b []byte, gone int64) error { return data(Piece{Stderr: b, StderrGone: gone}) })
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
		if files[i], err = appendTo(d.path(j, name), keep(j)); err != nil {
			if i > 0 {
				files[0].Close()
			}
			return files, err
		}
	}
	return files, nil
}

// appendTo opens a file that keeps the last of what it gets, or all of it if keep is 0.
func appendTo(path string, keep int64) (*Appended, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &Appended{f: f, Size: size, trim: trimmer{path: path, keep: keep}}, nil
}

// tail reads a file that may not be there yet, and grows.
type tail struct {
	path   string
	offset int64
	// trimmed is whether its beginning may go.
	trimmed bool
	f       *os.File
}

// read sends some of what there is, and says if there may be more.
func (t *tail) read(send func(b []byte, gone int64) error) (more bool, err error) {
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
	// It checks after it reads, as the beginning may go meanwhile.
	if t.trimmed {
		from, err := begins(t.path)
		if err != nil {
			return false, err
		}
		if _, err := os.Stat(t.path); errors.Is(err, fs.ErrNotExist) {
			// The job was forgotten, and where its file begins too.
			return false, nil
		} else if err != nil {
			return false, err
		}
		if gone := from - t.offset; gone > 0 {
			t.offset = from
			return true, send(nil, gone)
		}
	}
	t.offset += int64(n)
	return true, send(buf[:n], 0)
}

func (t *tail) close() {
	if t.f != nil {
		t.f.Close()
	}
}
