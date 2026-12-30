package runner

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/lachaloupe/borgy/internal/job"
)

// A service's output has no end, so only the last of it is kept: the beginning of its files becomes a hole, which takes no room.
// All the rest keeps its place, so whoever reads or writes them goes on as if nothing had changed.
const (
	// trimStep is how much goes at once.
	trimStep = 8 << 20
	// lineMax is how far to look for the beginning of a line.
	lineMax = 64 << 10
)

// kept is how much of each file of a service stays.
var kept int64 = 32 << 20

// punch is a variable for tests to have it fail.
var punch = punchHole

// keep is how much of each of the job's files stays, or 0 for all.
func keep(j job.Job) int64 {
	if j.Service == "" {
		return 0
	}
	return kept
}

// trimmer trims a file that grows.
type trimmer struct {
	path string
	keep int64
	gone int64
	// after is when to try again, after an error.
	after time.Time
}

// grown trims the file, if it is time to, now that it has size.
func (t *trimmer) grown(size int64) error {
	if t.keep == 0 || size-t.gone < t.keep+trimStep || time.Now().Before(t.after) {
		return nil
	}
	// Whole pieces of the disk go.
	to := (size - t.keep) >> 20 << 20
	if err := cut(t.path, to); err != nil {
		if errors.Is(err, errors.ErrUnsupported) {
			// The file system can't, and never will.
			t.keep = 0
		}
		t.after = time.Now().Add(time.Minute)
		return err
	}
	t.gone = to
	return nil
}

// cut has the file begin at the first line after to.
func cut(path string, to int64) error {
	old, err := begins(path)
	if err != nil || old >= to {
		return err
	}
	// It isn't the file that is written to, as nothing could write elsewhere than at its end.
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, lineMax)
	n, err := f.ReadAt(buf, to)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	from := to + int64(bytes.IndexByte(buf[:n], '\n')) + 1
	// Who reads the file must know before.
	if err := setBegins(path, from); err != nil {
		return err
	}
	if err := punch(f.Fd(), to); err != nil {
		return errors.Join(err, setBegins(path, old))
	}
	return nil
}

// beginsFile is added to the name of a file whose beginning is gone, for one that says where the rest begins.
const beginsFile = ".begins"

func setBegins(path string, at int64) error {
	return writeFile(path+beginsFile, strconv.AppendInt(nil, at, 10))
}

// begins returns where a file begins.
// What was read from there on, before calling it, is what was written.
func begins(path string) (int64, error) {
	text, err := os.ReadFile(path + beginsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	return strconv.ParseInt(string(text), 10, 64)
}

// Appended is one of a job's files, to add output to.
type Appended struct {
	f *os.File
	// Size is how much it had, and got.
	Size int64
	trim trimmer
}

func (a *Appended) Write(p []byte) (int, error) {
	n, err := a.f.Write(p)
	a.Size += int64(n)
	if err := a.trim.grown(a.Size); err != nil {
		slog.Warn("trim a service's output", "file", a.trim.path, "error", err)
	}
	return n, err
}

// Skip leaves out bytes that are gone where they come from: what comes next has its place, and what was before goes too.
func (a *Appended) Skip(n int64) error {
	if n <= 0 {
		return nil
	}
	to := a.Size + n
	if err := setBegins(a.trim.path, to); err != nil {
		return err
	}
	if err := a.f.Truncate(to); err != nil {
		return err
	}
	a.Size = to
	f, err := os.OpenFile(a.trim.path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	// If it can't, it only takes more room.
	punch(f.Fd(), to)
	return nil
}

func (a *Appended) Close() error { return a.f.Close() }
