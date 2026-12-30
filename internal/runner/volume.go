package runner

import (
	"encoding/csv"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/lachaloupe/borgy/internal/job"
)

// Volumes is where the machine keeps the volumes that nobody gave a directory to.
func (d Dirs) Volumes() string { return filepath.Join(filepath.Dir(string(d)), "volumes") }

// makeVolumes makes the directories of the job's volumes that are borgy's own: others must be there.
func (d Dirs) makeVolumes(j job.Job) error {
	for _, dir := range j.Given.Volumes {
		if filepath.Dir(dir) != d.Volumes() {
			continue
		}
		if err := os.MkdirAll(d.Volumes(), 0o700); err != nil {
			return err
		}
		if err := os.Mkdir(dir, 0o700); errors.Is(err, fs.ErrExist) {
			// A container may have made it its own.
			continue
		} else if err != nil {
			return err
		}
		// A container may run as any user; nobody else gets past borgy's directory.
		if err := os.Chmod(dir, 0o777); err != nil {
			return err
		}
	}
	return nil
}

// mount is what docker's --mount takes for a volume: fields of CSV.
func mount(v job.Volume, given map[string]string) string {
	dir := v.Dir
	if v.Name != "" {
		dir = given[v.Name]
	}
	fields := []string{"type=bind", "source=" + dir, "target=" + v.At}
	if v.ReadOnly {
		fields = append(fields, "readonly")
	}
	var line strings.Builder
	w := csv.NewWriter(&line)
	w.Write(fields)
	w.Flush()
	return strings.TrimSuffix(line.String(), "\n")
}
