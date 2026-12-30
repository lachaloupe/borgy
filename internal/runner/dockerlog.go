package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/lachaloupe/borgy/internal/job"
)

// markFile says how far the output of a service's container was copied.
const markFile = "docker.json"

// window is the pieces of a container's output from a time on, which Docker finds again even if it dropped what was before.
// Their times are only about in order: Docker writes stdout and stderr each on its own.
type window struct {
	Since time.Time `json:"since"`
	// First is the time of the first of them, and Seen how many came so far.
	First time.Time `json:"first"`
	Seen  int       `json:"seen"`
}

func (w *window) see(when time.Time) {
	if when.Before(w.Since) {
		return
	}
	if w.Seen++; w.Seen == 1 {
		w.First = when
	}
}

// settle is how long a window waits to be of use, for no older piece to come late.
const settle = 5 * time.Second

// mark is a place in a container's output: after those of the window that were seen.
type mark struct {
	window
	// Last is the latest time so far.
	Last time.Time `json:"last"`
	// Back is the latest time from before the clock was set back, as long as the window begins before it.
	Back time.Time `json:"back,omitzero"`
	// Sizes are what the job's files had then: they may have more since.
	Sizes [2]int64 `json:"sizes"`
}

// serviceOutput is output for a service: Docker keeps only the last of its output, so it asks for what comes after the mark.
func (d *Docker) serviceOutput(ctx context.Context, j job.Job, follow bool) error {
	files, err := d.Dirs.Append(j)
	if err != nil {
		return err
	}
	defer files[0].Close()
	defer files[1].Close()
	path := d.Dirs.path(j, markFile)
	var m mark
	if data, err := os.ReadFile(path); err == nil {
		err = json.Unmarshal(data, &m)
		if err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return copyOutput(m, files, follow, func(m mark) error { return m.save(path) }, func(m mark, follow bool, piece func(int, []byte) error) error {
		query := fmt.Sprintf("/containers/%s/logs?stdout=1&stderr=1&timestamps=1&follow=%t", d.name(j), follow)
		if !m.Since.IsZero() {
			query += fmt.Sprintf("&since=%d.%09d", m.Since.Unix(), m.Since.Nanosecond())
		}
		if err := dockerGet(ctx, query, func(r io.Reader) error { return frames(r, piece) }); err != nil {
			return d.reason(ctx, err)
		}
		return nil
	})
}

// copyOutput copies what comes after a mark, that get gives from its window on, and saves how far it went.
func copyOutput(m mark, files [2]*Appended, follow bool, save func(mark) error, get func(mark, bool, func(int, []byte) error) error) error {
	// If the clock was set back, only all that Docker has tells if the mark's place is still there: it may never come otherwise.
	for found := m.Back.IsZero(); ; found = true {
		c := newCopier(m, files[0], files[1], [2]int64{files[0].Size, files[1].Size})
		saved := time.Now()
		c.moved = func(m mark) error {
			if time.Since(saved) < time.Second {
				return nil
			}
			saved = time.Now()
			return save(m)
		}
		err := get(m, follow && found, c.piece)
		if saveErr := save(c.reached()); saveErr != nil {
			return saveErr
		}
		if err != nil || found || c.began && !follow {
			return err
		}
		if m = c.reached(); !c.began {
			m.Back = time.Time{}
		}
	}
}

func (m mark) save(path string) error {
	if m.Last.IsZero() {
		return nil
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeFile(path, data)
}

// copier copies the pieces of a container's output that come after a mark, but for those that the files have.
type copier struct {
	from  mark
	at    mark
	sizes [2]int64
	out   [2]*skipper
	moved func(mark) error
	// skip is how many pieces came before the mark, and late says that it is gone, so that only the time tells.
	began bool
	skip  int
	late  bool
	// passed says that something new came.
	passed bool
	// next takes the place of at's window once it settled, for a mark to need little of the output again.
	next  *window
	since time.Time
	now   func() time.Time
}

func newCopier(from mark, stdout, stderr io.Writer, sizes [2]int64) *copier {
	c := &copier{from: from, at: from, sizes: sizes, skip: from.Seen, moved: func(mark) error { return nil }, now: time.Now}
	for i, w := range []io.Writer{stdout, stderr} {
		c.out[i] = &skipper{w: w, skip: max(sizes[i]-from.Sizes[i], 0)}
	}
	return c
}

// reached is the mark to go on from.
func (c *copier) reached() mark {
	if c.late && !c.passed {
		// It hasn't counted yet all that the files have.
		return c.from
	}
	return c.at
}

// piece takes a line, or part of one if it is long, after its time.
func (c *copier) piece(stream int, p []byte) error {
	stamp, text, ok := bytes.Cut(p, []byte(" "))
	when, err := time.Parse(time.RFC3339Nano, string(stamp))
	if !ok || err != nil {
		return fmt.Errorf("docker gives output without its time: %.40q", p)
	}
	if !c.began && !c.from.Back.IsZero() && !when.Equal(c.from.First) {
		// Docker gives what has a later time too, from before the clock was set back: the window comes after.
		return nil
	}
	if !c.began && c.from.Seen > 0 && !when.Equal(c.from.First) {
		// Docker dropped the first, and maybe more: nothing says how much of the rest the files have.
		c.late, c.skip = true, 0
		c.out[0].skip, c.out[1].skip = 0, 0
		c.at.window, c.at.Sizes = window{Since: c.from.Since}, c.sizes
	}
	c.began = true
	if c.skip > 0 {
		// Docker may give those that came a little late too, which the window doesn't count.
		if !when.Before(c.from.Since) {
			c.skip--
		}
		return nil
	}
	if c.late && !when.After(c.from.Last) {
		c.at.see(when)
		return nil
	}
	if _, err := c.out[stream].Write(text); err != nil {
		return err
	}
	if c.at.Last.Sub(when) > settle {
		// The clock was set back: a window that begins later would have Docker give nothing until then.
		if c.at.Last.After(c.at.Back) {
			c.at.Back = c.at.Last
		}
		c.at.window, c.at.Last, c.next = window{Since: when}, when, nil
	}
	c.passed = true
	// Only now: if some of it isn't there, it comes again.
	c.at.see(when)
	c.at.Sizes[stream] += int64(len(text))
	if when.After(c.at.Last) {
		c.at.Last = when
	}
	if c.next == nil {
		c.next, c.since = &window{Since: c.at.Last.Add(1)}, c.now()
	} else if c.next.see(when); c.next.Seen > 0 && c.now().Sub(c.since) >= settle {
		c.at.window, c.next = *c.next, nil
		if c.at.Since.After(c.at.Back) {
			c.at.Back = time.Time{}
		}
	}
	return c.moved(c.at)
}
