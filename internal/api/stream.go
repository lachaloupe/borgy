package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/lachaloupe/borgy/internal/stream"
)

// streamProtocol is what a connection is upgraded to, for a stream.Conn.
const streamProtocol = "borgy-stream"

// upgraded is a connection, some of whose bytes were read ahead.
type upgraded struct {
	net.Conn
	in *bufio.Reader
}

func (u *upgraded) Read(p []byte) (int, error) { return u.in.Read(p) }

func (u *upgraded) CloseWrite() error {
	if c, ok := u.Conn.(interface{ CloseWrite() error }); ok {
		return c.CloseWrite()
	}
	return stream.ErrNoCloseWrite
}

// Splice has a request that asks for it become a connection to what open returns, until either ends.
func Splice(w http.ResponseWriter, r *http.Request, status func(error) int, open func() (stream.Conn, error)) {
	if r.Header.Get("Upgrade") != streamProtocol {
		Answer(w, r, status, nil, Error{http.StatusUpgradeRequired, "the request must ask for " + streamProtocol})
		return
	}
	target, err := open()
	if err != nil {
		Answer(w, r, status, nil, err)
		return
	}
	defer target.Close()
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		Answer(w, r, status, nil, err)
		return
	}
	defer conn.Close()
	conn.SetDeadline(time.Time{})
	buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + streamProtocol + "\r\n\r\n")
	if err := buf.Flush(); err != nil {
		return
	}
	// Only what was read ahead: net/http's reader cancels the request once the client ends its side, though it may wait for an answer.
	ahead, _ := buf.Peek(buf.Reader.Buffered())
	in := bufio.NewReader(io.MultiReader(bytes.NewReader(bytes.Clone(ahead)), conn))
	stream.Splice(r.Context(), &upgraded{conn, in}, target)
}

// Open makes a request that Splice answers. Only a client that NewClient made can.
func (c *Client) Open(ctx context.Context, path string, params any) (stream.Conn, error) {
	body, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest("POST", "http://borgy"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", streamProtocol)
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	fail := func(err error) (stream.Conn, error) {
		conn.Close()
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, err
	}
	if err := req.Write(conn); err != nil {
		return fail(err)
	}
	in := bufio.NewReader(conn)
	resp, err := http.ReadResponse(in, req)
	if err != nil {
		return fail(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return fail(problem(resp))
	}
	return &upgraded{conn, in}, nil
}

// maxLine is more than the parameters of a stream over HTTP/2 need.
const maxLine = 1 << 20

// served is the side of a stream over HTTP/2 that answers: it ends once its handler returns.
type served struct {
	in    io.Reader
	body  io.Closer
	w     http.ResponseWriter
	flush func() error
}

func (s *served) Read(p []byte) (int, error) { return s.in.Read(p) }
func (s *served) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	return n, errors.Join(err, s.flush())
}
func (s *served) CloseWrite() error { return stream.ErrNoCloseWrite }
func (s *served) Close() error      { return s.body.Close() }

// SpliceHTTP2 answers OpenHTTP2: the request's body has params on its first line, for v, and then what goes to what open returns.
func SpliceHTTP2(w http.ResponseWriter, r *http.Request, status func(error) int, v any, open func() (stream.Conn, error)) {
	in := bufio.NewReader(r.Body)
	line, err := in.ReadSlice('\n')
	for full := []byte(nil); errors.Is(err, bufio.ErrBufferFull) && len(full) < maxLine; {
		full = append(full, line...)
		line, err = in.ReadSlice('\n')
		if !errors.Is(err, bufio.ErrBufferFull) {
			line = append(full, line...)
		}
	}
	if err == nil {
		err = json.Unmarshal(line, v)
	}
	if err != nil {
		Answer(w, r, status, nil, Refuse(err))
		return
	}
	target, err := open()
	if err != nil {
		Answer(w, r, status, nil, err)
		return
	}
	s := &served{in, r.Body, w, http.NewResponseController(w).Flush}
	w.WriteHeader(http.StatusOK)
	s.flush()
	stream.Splice(r.Context(), s, target)
}

// opened is the side of a stream over HTTP/2 that asks.
type opened struct {
	io.ReadCloser
	*io.PipeWriter
	cancel func()
}

func (o *opened) CloseWrite() error { return o.PipeWriter.Close() }
func (o *opened) Close() error {
	o.cancel()
	o.PipeWriter.CloseWithError(net.ErrClosed)
	return o.ReadCloser.Close()
}

// OpenHTTP2 makes a request that SpliceHTTP2 answers. Only a client whose transport speaks HTTP/2 can.
func (c *Client) OpenHTTP2(ctx context.Context, path string, params any) (stream.Conn, error) {
	line, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	r, w := io.Pipe()
	// The transport closes it if the answer comes first, such as a refusal.
	body := struct {
		io.Reader
		io.Closer
	}{io.MultiReader(strings.NewReader(string(line)+"\n"), r), r}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://borgy"+path, body)
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = problem(resp)
	}
	if err != nil {
		cancel()
		w.Close()
		return nil, unwrap(err)
	}
	return &opened{resp.Body, w, cancel}, nil
}
