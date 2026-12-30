package runner

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lachaloupe/borgy/internal/job"
)

// lines writes numbered lines of 100 bytes.
func lines(from, to int) []byte {
	var b bytes.Buffer
	for i := from; i < to; i++ {
		fmt.Fprintf(&b, "%09d%s\n", i, strings.Repeat(".", 90))
	}
	return b.Bytes()
}

func room(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Blocks * 512
}

func readAll(t *testing.T, o *Output) (text []byte, gone int64) {
	t.Helper()
	if err := o.Read(func(p Piece) error {
		text = append(text, p.Stdout...)
		gone += p.StdoutGone
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return text, gone
}

func TestTrim(t *testing.T) {
	defer func(n int64) { kept = n }(kept)
	kept = 4 << 20
	d := Dirs(t.TempDir())
	const n = 300_000 // lines, 30 MB
	for _, service := range []string{"", "web"} {
		j := job.Job{ID: "job" + service, Service: service}
		files, err := d.Append(j)
		if err != nil {
			t.Fatal(err)
		}
		follows := d.Output(j, 0, 0)
		var followed []byte
		for i := 0; i < n; i += 10_000 {
			if _, err := files[0].Write(lines(i, i+10_000)); err != nil {
				t.Fatal(err)
			}
			text, gone := readAll(t, follows)
			if gone != 0 {
				t.Errorf("%d bytes are gone before they were read", gone)
			}
			followed = append(followed, text...)
		}
		follows.Close()
		all := lines(0, n)
		if !bytes.Equal(followed, all) {
			t.Error("who follows misses some")
		}
		o := d.Output(j, 0, 0)
		text, gone := readAll(t, o)
		o.Close()
		used := room(t, d.File(j, Stdout))
		if service == "" {
			if gone != 0 || !bytes.Equal(text, all) {
				t.Errorf("a job lost %d bytes", gone)
			}
			continue
		}
		if gone+int64(len(text)) != int64(len(all)) || !bytes.HasSuffix(all, text) || text[9] != '.' || int64(len(text)) < kept {
			t.Errorf("%d bytes are gone, %d are left: %.30q", gone, len(text), text)
		}
		if used > kept+trimStep+1<<20 {
			t.Errorf("it takes %d bytes", used)
		}

		// A copy that comes late has the same, in the same place.
		copied := job.Job{ID: "copy", Service: "web"}
		to, err := d.Append(copied)
		if err != nil {
			t.Fatal(err)
		}
		to[0].Write(lines(0, 10))
		o = d.Output(j, to[0].Size, 0)
		if err := o.Read(func(p Piece) error {
			if err := to[0].Skip(p.StdoutGone); err != nil {
				return err
			}
			_, err := to[0].Write(p.Stdout)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if to[0].Size != int64(len(all)) || room(t, d.File(copied, Stdout)) > kept+trimStep+1<<20 {
			t.Errorf("the copy has %d bytes, and takes %d", to[0].Size, room(t, d.File(copied, Stdout)))
		}
		late, gone := readAll(t, d.Output(copied, 0, 0))
		if gone+int64(len(late)) != int64(len(all)) || !bytes.Equal(text, late) {
			t.Errorf("the copy: %d bytes are gone, %d are left of %d: %.30q", gone, len(late), len(text), late)
		}
	}
	for _, offset := range []int64{0, 5, 1 << 62} {
		if text, gone := readAll(t, d.Output(job.Job{ID: "none", Service: "web"}, offset, 0)); len(text) != 0 || gone != 0 {
			t.Errorf("no file: got %q, %d", text, gone)
		}
	}
}

func TestCopier(t *testing.T) {
	type piece struct {
		at     time.Time
		stream int
		text   string
	}
	moved := 0
	r := rand.New(rand.NewPCG(1, 2))
	for range 300 {
		// Times go on, but for some that come a little late, or twice.
		var log []piece
		clock := time.Unix(1000, 0).UTC()
		for i := range 200 {
			clock = clock.Add(time.Duration(r.IntN(3)) * time.Second / 2)
			log = append(log, piece{clock.Add(-time.Duration(r.IntN(3)) * 100 * time.Millisecond), r.IntN(2), fmt.Sprintln(i)})
		}
		var want, got [2]bytes.Buffer
		for _, p := range log {
			want[p.stream].WriteString(p.text)
		}
		var saved mark
		for end := 0; end < len(log); {
			end = min(end+r.IntN(60), len(log))
			c := newCopier(saved, &got[0], &got[1], [2]int64{int64(got[0].Len()), int64(got[1].Len())})
			for _, p := range log[:end] {
				// As Docker does.
				if p.at.Before(saved.Since) {
					continue
				}
				c.now = func() time.Time { return p.at }
				if err := c.piece(p.stream, []byte(p.at.Format(time.RFC3339Nano)+" "+p.text)); err != nil {
					t.Fatal(err)
				}
				// It may end without another mark.
				if r.IntN(3) == 0 {
					saved = c.at
				}
			}
		}
		if got[0].String() != want[0].String() || got[1].String() != want[1].String() {
			t.Fatalf("got %q, %q, want %q, %q", &got[0], &got[1], &want[0], &want[1])
		}
		if !saved.Since.IsZero() {
			moved++
		}
	}
	if moved < 290 {
		t.Errorf("only %d marks need less than all of the output", moved)
	}
	// Docker dropped the first pieces.
	at := func(n int64) time.Time { return time.Unix(n, 0).UTC() }
	var stdout, stderr bytes.Buffer
	stdout.WriteString("a\nb\n")
	c := newCopier(mark{window: window{Since: at(1), First: at(1), Seen: 2}, Last: at(2), Sizes: [2]int64{4, 0}}, &stdout, &stderr, [2]int64{4, 0})
	for i, text := range []string{"b\n", "c\n"} {
		if err := c.piece(0, []byte(at(int64(i+2)).Format(time.RFC3339Nano)+" "+text)); err != nil {
			t.Fatal(err)
		}
	}
	if stdout.String() != "a\nb\nc\n" || c.at.Sizes != [2]int64{6, 0} || c.at.Seen != 2 {
		t.Errorf("got %q, %+v", &stdout, c.at)
	}
	if err := c.piece(0, []byte("no time")); err == nil {
		t.Error("a piece without its time")
	}
}

// A gap within a block leaves zeros, which aren't output, unlike those that the service writes.
func TestSmallGap(t *testing.T) {
	d, j := Dirs(t.TempDir()), job.Job{ID: "a", Service: "web"}
	files, err := d.Append(j)
	if err != nil {
		t.Fatal(err)
	}
	files[0].Write([]byte("old\n"))
	o := d.Output(j, 0, 0)
	defer o.Close()
	if text, _ := readAll(t, o); string(text) != "old\n" {
		t.Errorf("got %q", text)
	}
	for _, n := range []int64{100, 100_000} {
		if err := files[0].Skip(n); err != nil {
			t.Fatal(err)
		}
		files[0].Write([]byte("cut\nnew\n"))
		if text, gone := readAll(t, o); string(text) != "cut\nnew\n" || gone != n {
			t.Errorf("got %q after %d bytes", text, gone)
		}
		zeros := make([]byte, 100_000)
		files[0].Write(zeros)
		if text, gone := readAll(t, o); !bytes.Equal(text, zeros) || gone != 0 {
			t.Errorf("got %d bytes after %d", len(text), gone)
		}
	}
}

// full is a disk that has room for some bytes only.
type full struct {
	bytes.Buffer
	room int
}

func (f *full) Write(p []byte) (int, error) {
	n := min(len(p), f.room)
	f.room -= n
	f.Buffer.Write(p[:n])
	if n < len(p) {
		return n, io.ErrShortWrite
	}
	return n, nil
}

func TestCopierFullDisk(t *testing.T) {
	pieces := []string{"first\n", "second\n", "third\n"}
	out := &full{room: 9}
	give := func(c *copier) error {
		for i, text := range pieces {
			if err := c.piece(0, []byte(time.Unix(int64(i+1), 0).UTC().Format(time.RFC3339Nano)+" "+text)); err != nil {
				return err
			}
		}
		return nil
	}
	c := newCopier(mark{}, out, out, [2]int64{})
	if give(c) == nil {
		t.Error("no error")
	}
	out.room = 1000
	if err := give(newCopier(c.at, out, out, [2]int64{int64(out.Len()), 0})); err != nil || out.String() != strings.Join(pieces, "") {
		t.Errorf("got %q, %v", out.String(), err)
	}
}

// A file system that can't leaves the file as it was.
func TestTrimFails(t *testing.T) {
	defer func(f func(uintptr, int64) error) { punch = f }(punch)
	d, j := Dirs(t.TempDir()), job.Job{ID: "a", Service: "web"}
	files, err := d.Append(j)
	if err != nil {
		t.Fatal(err)
	}
	if err := files[0].Skip(5 << 20); err != nil {
		t.Fatal(err)
	}
	punch = func(uintptr, int64) error { return syscall.EOPNOTSUPP }
	all := lines(0, 30_000)
	files[0].Write(all)
	if err := cut(d.File(j, Stdout), 6<<20); err == nil {
		t.Error("no error")
	}
	// It gives up only if it never will, and otherwise tries again, later.
	never := trimmer{path: d.File(j, Stdout), keep: 1}
	if never.grown(1<<30) == nil || never.keep != 0 {
		t.Errorf("got %+v", never)
	}
	later := trimmer{path: t.TempDir() + "/none", keep: 1}
	if later.grown(1<<30) == nil || later.grown(1<<30) != nil {
		t.Error("no error, or two at once")
	}
	if later.after = time.Now(); later.grown(1<<30) == nil {
		t.Error("it didn't try again")
	}
	if text, gone := readAll(t, d.Output(j, 0, 0)); gone != 5<<20 || !bytes.Equal(text, all) {
		t.Errorf("%d bytes are gone, %d are left", gone, len(text))
	}
}

// The clock is set back by an hour: what comes next isn't lost, nor what came before copied again.
func TestCopierClockBack(t *testing.T) {
	type piece struct {
		at   time.Time
		text string
	}
	var log []piece
	add := func(from int64, n int) {
		for i := range n {
			log = append(log, piece{time.Unix(from+int64(i), 0).UTC(), fmt.Sprintln(len(log))})
		}
	}
	add(7200, 100)
	add(3600, 100)
	// Docker leaves out what is older only until the first that isn't, or all of it if it is an old one:
	// then what comes once the clock is set back is found only by who asked for all of the output.
	for _, all := range []bool{true, false} {
		for _, step := range []int{1, 7, 30, 101, 150} {
			var out bytes.Buffer
			var saved mark
			for end := 0; end < len(log); {
				if end += step; all {
					end = max(end, 130)
				}
				end = min(end, len(log))
				c := newCopier(saved, &out, io.Discard, [2]int64{int64(out.Len()), 0})
				began := false
				for i, p := range log[:end] {
					if p.at.Before(saved.Since) && (all || !began) {
						continue
					}
					began = true
					c.now = func() time.Time { return time.Unix(int64(i), 0) }
					if err := c.piece(0, []byte(p.at.Format(time.RFC3339Nano)+" "+p.text)); err != nil {
						t.Fatal(err)
					}
				}
				saved = c.at
				if end > 100 && saved.Since.After(log[end-1].at) {
					t.Errorf("%d at a time: after %d, it asks for what comes after %s", step, end, saved.Since)
				}
				want := ""
				for _, p := range log[:end] {
					want += p.text
				}
				if out.String() != want {
					t.Fatalf("%d at a time: after %d, got %q, want %q", step, end, &out, want)
				}
			}
		}
	}
}

// Who still reads the output of a job that is forgotten doesn't take the hole for output.
func TestForgotten(t *testing.T) {
	d, j := Dirs(t.TempDir()), job.Job{ID: "a", Service: "web"}
	files, err := d.Append(j)
	if err != nil {
		t.Fatal(err)
	}
	files[0].Write([]byte("old\n"))
	o := d.Output(j, 0, 0)
	defer o.Close()
	readAll(t, o)
	files[0].Skip(1 << 20)
	files[0].Write([]byte("new\n"))
	if err := os.RemoveAll(d.path(j)); err != nil {
		t.Fatal(err)
	}
	if text, gone := readAll(t, o); len(text) != 0 || gone != 0 {
		t.Errorf("got %d bytes after %d", len(text), gone)
	}
}

// Docker dropped the place of a mark from after the clock was set back: what it still has isn't lost.
func TestCopyClockBackDropped(t *testing.T) {
	at := func(n int64) time.Time { return time.Unix(n, 0).UTC() }
	m := mark{window: window{Since: at(10), First: at(10), Seen: 2}, Last: at(11), Back: at(100), Sizes: [2]int64{4, 0}}
	for _, log := range [][]int64{{98, 99, 10, 11, 12, 13}, {12, 13}} {
		for _, follow := range []bool{true, false} {
			d, j := Dirs(t.TempDir()), job.Job{ID: "a", Service: "web"}
			files, err := d.Append(j)
			if err != nil {
				t.Fatal(err)
			}
			files[0].Write([]byte("10\n11\n"))
			m.Sizes[0] = files[0].Size
			followed := 0
			err = copyOutput(m, files, follow, func(mark) error { return nil }, func(_ mark, follow bool, piece func(int, []byte) error) error {
				if follow {
					followed++
				}
				for _, n := range log {
					if err := piece(0, fmt.Appendf(nil, "%s %d\n", at(n).Format(time.RFC3339Nano), n)); err != nil {
						return err
					}
				}
				return nil
			})
			if text, _ := readAll(t, d.Output(j, 0, 0)); err != nil || string(text) != "10\n11\n12\n13\n" || followed > 1 || follow != (followed == 1) {
				t.Errorf("%v: got %q, %v, followed %d times", log, text, err, followed)
			}
		}
	}
}

// Docker dropped the place of a mark, and the copy that finds out is cut short: the next one doesn't copy again what the files have.
func TestCopyLateCutShort(t *testing.T) {
	at := func(n int64) time.Time { return time.Unix(n, 0).UTC() }
	d, j := Dirs(t.TempDir()), job.Job{ID: "a", Service: "web"}
	files, err := d.Append(j)
	if err != nil {
		t.Fatal(err)
	}
	want := ""
	for n := range 10 {
		want += fmt.Sprintln(n)
	}
	files[0].Write([]byte(want))
	m := mark{window: window{Since: at(0), First: at(0), Seen: 10}, Last: at(9), Sizes: [2]int64{files[0].Size, 0}}
	for _, last := range []int64{4, 12, 14} {
		copyOutput(m, files, false, func(saved mark) error { m = saved; return nil }, func(_ mark, _ bool, piece func(int, []byte) error) error {
			for n := int64(2); n <= last; n++ {
				if at(n).Before(m.Since) {
					continue
				}
				if err := piece(0, fmt.Appendf(nil, "%s %d\n", at(n).Format(time.RFC3339Nano), n)); err != nil {
					return err
				}
			}
			return io.ErrUnexpectedEOF
		})
	}
	for n := 10; n <= 14; n++ {
		want += fmt.Sprintln(n)
	}
	if text, _ := readAll(t, d.Output(j, 0, 0)); string(text) != want {
		t.Errorf("got %q, want %q", text, want)
	}
}
