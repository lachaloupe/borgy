package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"

	"github.com/lachaloupe/borgy/internal/api"
	"github.com/lachaloupe/cli"
)

// errFile says that a command takes a file or flags, not both.
var errFile = errors.New("--file has all of it: only --dry-run goes with it")

// only says if args has nothing but what allowed has.
func only[T any](args, allowed T) bool { return reflect.DeepEqual(args, allowed) }

// read reads a file, or - for this command's input, as borgy's API reads a request.
func read(ctx context.Context, path string, v any) error {
	r := cli.Stdin(ctx)
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		r = f
	}
	if err := api.Read(r, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// write writes what --file takes.
func write(w io.Writer, v any) error {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	return e.Encode(v)
}
