// Package store keeps a cluster's state in SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/lachaloupe/borgy/internal/job"
	_ "github.com/ncruces/go-sqlite3/driver" // the driver sqlite3
)

// migrations are what makes each version of the database from the one before: a release's never change.
var migrations = []string{`
CREATE TABLE cluster (
	id TEXT NOT NULL
);
INSERT INTO cluster (id) VALUES (lower(hex(randomblob(8))));
CREATE TABLE jobs (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	id TEXT NOT NULL UNIQUE,
	account TEXT NOT NULL,
	owner TEXT NOT NULL,
	spec TEXT NOT NULL,
	state TEXT NOT NULL,
	stop INTEGER NOT NULL,
	exit_code INTEGER NOT NULL,
	error TEXT NOT NULL,
	created INTEGER NOT NULL,
	started INTEGER NOT NULL,
	ended INTEGER NOT NULL,
	remains INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX jobs_active ON jobs (seq) WHERE state IN ('queued', 'starting', 'running');
CREATE INDEX jobs_remains ON jobs (seq) WHERE remains;
`}

var (
	// ErrNotFound says that there is no such job.
	ErrNotFound = errors.New("no such job")
	// ErrAmbiguous says that there are several.
	ErrAmbiguous = errors.New("the IDs of several jobs start with")
)

// Store is an open database.
type Store struct {
	db *sql.DB
	// Cluster is an ID of the cluster's own.
	Cluster string
}

// Open opens the database in the file path, which it makes if there is none.
func Open(path string) (*Store, error) {
	// SQLite would let others read a file that it makes itself.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("a newer borgy made it: its version is %d, and this borgy knows %d", version, len(migrations))
	}
	for ; version < len(migrations); version++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[version] + fmt.Sprintf("PRAGMA user_version = %d;", version+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return s.db.QueryRow("SELECT id FROM cluster").Scan(&s.Cluster)
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Add adds a job.
func (s *Store) Add(ctx context.Context, j job.Job) error {
	spec, err := json.Marshal(j.Spec)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO jobs (id, account, owner, spec, state, stop, exit_code, error, created, started, ended)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.Account, j.Owner, string(spec), string(j.State), j.Stop, j.ExitCode, j.Error, millis(j.Created), millis(j.Started), millis(j.Ended))
	return err
}

// Update writes what became of a job.
func (s *Store) Update(ctx context.Context, j job.Job) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE jobs SET state = ?, stop = ?, exit_code = ?, error = ?, started = ?, ended = ?, remains = ? WHERE id = ?`,
		string(j.State), j.Stop, j.ExitCode, j.Error, millis(j.Started), millis(j.Ended), j.Remains, j.ID)
	return err
}

const columns = "SELECT id, account, owner, spec, state, stop, exit_code, error, created, started, ended, remains FROM jobs "

// Get returns the job whose ID starts with id, if only one's does.
func (s *Store) Get(ctx context.Context, id string) (job.Job, error) {
	if id == "" {
		return job.Job{}, ErrNotFound
	}
	jobs, err := s.query(ctx, columns+"WHERE substr(id, 1, length(?1)) = ?1 LIMIT 2", id)
	switch {
	case err != nil:
		return job.Job{}, err
	case len(jobs) == 0:
		return job.Job{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	case len(jobs) > 1:
		return job.Job{}, fmt.Errorf("%w %s", ErrAmbiguous, id)
	}
	return jobs[0], nil
}

// Active returns the jobs that haven't ended, the oldest first.
func (s *Store) Active(ctx context.Context) ([]job.Job, error) {
	return s.query(ctx, columns+"WHERE state IN ('queued', 'starting', 'running') ORDER BY seq")
}

// Remaining returns the jobs that ended, and that something may be left of.
func (s *Store) Remaining(ctx context.Context) ([]job.Job, error) {
	return s.query(ctx, columns+"WHERE remains ORDER BY seq")
}

// All returns all the jobs, the oldest first.
func (s *Store) All(ctx context.Context) ([]job.Job, error) {
	return s.query(ctx, columns+"ORDER BY seq")
}

func (s *Store) query(ctx context.Context, query string, args ...any) ([]job.Job, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []job.Job{}
	for rows.Next() {
		var j job.Job
		var spec, state string
		var created, started, ended int64
		if err := rows.Scan(&j.ID, &j.Account, &j.Owner, &spec, &state, &j.Stop, &j.ExitCode, &j.Error, &created, &started, &ended, &j.Remains); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(spec), &j.Spec); err != nil {
			return nil, fmt.Errorf("job %s: %w", j.ID, err)
		}
		j.State = job.State(state)
		j.Created, j.Started, j.Ended = date(created), date(started), date(ended)
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// millis and date keep the zero time as 0.
func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func date(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}
