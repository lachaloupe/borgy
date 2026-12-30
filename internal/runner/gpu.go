package runner

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// GPU is one of a machine's.
type GPU struct {
	// ID is what NVIDIA's tools know it by.
	ID   string `json:"id"`
	Name string `json:"name"`
	// Mem is in bytes.
	Mem int64 `json:"mem"`
}

// askTime is how long nvidia-smi has to answer, and asking is held while one runs: with a driver that is stuck, nothing can end it.
var (
	askTime = 10 * time.Second
	asking  = make(chan struct{}, 1)
)

// mayHaveGPUs says if a job that has none is to be told so.
func mayHaveGPUs() bool {
	_, err := exec.LookPath("nvidia-smi")
	return err == nil
}

// gpus finds the machine's NVIDIA GPUs, with their driver's command: without it, there is none.
func gpus(ctx context.Context) ([]GPU, error) {
	path, err := exec.LookPath("nvidia-smi")
	if err != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	type answer struct {
		out []byte
		err error
	}
	late := errors.New("nvidia-smi doesn't answer: does the driver work?")
	select {
	case asking <- struct{}{}:
	case <-ctx.Done():
		return nil, late
	}
	answers := make(chan answer, 1)
	go func() {
		defer func() { <-asking }()
		cmd := exec.CommandContext(ctx, path, "--query-gpu=uuid,name,memory.total", "--format=csv,noheader,nounits")
		cmd.WaitDelay = time.Second
		out, err := cmd.Output()
		answers <- answer{out, err}
	}()
	select {
	case a := <-answers:
		if a.err != nil {
			// It says why on its stdout.
			return nil, fmt.Errorf("nvidia-smi: %w: %s", a.err, strings.TrimSpace(string(a.out)))
		}
		return parseGPUs(string(a.out))
	case <-ctx.Done():
		return nil, late
	}
}

func parseGPUs(out string) ([]GPU, error) {
	r := csv.NewReader(strings.NewReader(out))
	r.TrimLeadingSpace, r.FieldsPerRecord = true, 3
	lines, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("nvidia-smi: %w", err)
	}
	var found []GPU
	for _, line := range lines {
		// A GPU that shares the machine's memory has none to say.
		mem, _ := strconv.ParseInt(line[2], 10, 64)
		if line[0] == "" || strings.ContainsAny(line[0], ", ") {
			return nil, errors.New("nvidia-smi: a GPU has no ID")
		}
		found = append(found, GPU{ID: line[0], Name: line[1], Mem: mem << 20})
	}
	return found, nil
}
