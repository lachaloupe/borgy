package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/lachaloupe/borgy/internal/runner"
)

// maxBody is more than a request's body needs.
const maxBody = 16 << 20

// Refuse is an error in what a request asks for.
func Refuse(err error) error { return Error{http.StatusBadRequest, err.Error()} }

// ListenUnix listens on a socket that only this process may use, as its directory is locked.
func ListenUnix(path string) (net.Listener, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return net.Listen("unix", path)
}

// Serve answers requests until ctx ends, then returns once none is left.
func Serve(ctx context.Context, ln net.Listener, s *http.Server) error {
	// Each request holds it.
	var requests sync.RWMutex
	handler := s.Handler
	s.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.RLock()
		defer requests.RUnlock()
		unlessEnded(ctx)
		handler.ServeHTTP(w, r)
	})
	s.BaseContext = func(net.Listener) context.Context { return ctx }
	s.ReadHeaderTimeout = 10 * time.Second
	s.ErrorLog = slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn)
	defer context.AfterFunc(ctx, func() { s.Close() })()
	err := s.Serve(ln)
	if ctx.Err() == nil {
		return err
	}
	requests.Lock()
	defer requests.Unlock()
	return nil
}

// unlessEnded closes the request's connection, without an answer, if ctx ended: an error may then only be that this side ends, and the other is to ask again.
func unlessEnded(ctx context.Context) {
	if ctx.Err() != nil {
		panic(http.ErrAbortHandler)
	}
}

// Handle answers requests with f's result or its error, which has the status that status says unless it is an Error.
func Handle(status func(error) int, f func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		result, err := f(r)
		Answer(w, r, status, result, err)
	}
}

// Answer answers with result, or err.
func Answer(w http.ResponseWriter, r *http.Request, status func(error) int, result any, err error) {
	unlessEnded(r.Context())
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		e, ok := errors.AsType[Error](err)
		if !ok {
			e = Error{status(err), err.Error()}
		}
		w.WriteHeader(e.Status)
		result = e
	}
	json.NewEncoder(w).Encode(result)
}

// Stream answers with some Output, then with what f returns.
func Stream(w http.ResponseWriter, r *http.Request, f func(data func(runner.Piece) error, flush func() error) (Output, error)) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	out := json.NewEncoder(w)
	last, err := f(func(p runner.Piece) error { return out.Encode(Output{Piece: p}) }, http.NewResponseController(w).Flush)
	unlessEnded(r.Context())
	if err != nil {
		last = Output{Error: err.Error()}
	}
	out.Encode(last)
}

// Body reads a request's body.
// What checks requests on their way, such as brig, must read the same in it as borgy: unlike version 1 of the package, version 2 refuses names that come twice, and takes Image for no other than Image.
func Body(r *http.Request, v any) error {
	if err := Read(http.MaxBytesReader(nil, r.Body, maxBody), v); err != nil {
		return Refuse(err)
	}
	return nil
}

// Read reads all of r, one value in JSON, as strictly as Body.
func Read(r io.Reader, v any) error {
	return jsonv2.UnmarshalRead(r, v, jsonv2.RejectUnknownMembers(true))
}
