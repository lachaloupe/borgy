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
	"github.com/lachaloupe/borgy/internal/runner"
	_ "github.com/ncruces/go-sqlite3/driver" // the driver sqlite3
)

// migrations are what makes each version of the database from the one before: a release's never change.
var migrations = []string{`
CREATE TABLE cluster (
	id TEXT NOT NULL,
	listen TEXT NOT NULL DEFAULT '',
	upgrades INTEGER NOT NULL DEFAULT 1
);
INSERT INTO cluster (id) VALUES (lower(hex(randomblob(8))));
CREATE TABLE jobs (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	id TEXT NOT NULL UNIQUE,
	account TEXT NOT NULL,
	owner TEXT NOT NULL,
	service TEXT NOT NULL,
	spec TEXT NOT NULL,
	state TEXT NOT NULL,
	machine TEXT NOT NULL,
	given TEXT NOT NULL DEFAULT '{}',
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
CREATE INDEX jobs_service ON jobs (service, seq) WHERE service != '';
CREATE TABLE machines (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	key TEXT NOT NULL UNIQUE,
	capabilities TEXT NOT NULL,
	volumes TEXT NOT NULL,
	paused INTEGER NOT NULL,
	info TEXT NOT NULL
);
CREATE TABLE clients (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	key TEXT NOT NULL UNIQUE,
	added INTEGER NOT NULL
);
CREATE TABLE services (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	account TEXT NOT NULL,
	owner TEXT NOT NULL,
	spec TEXT NOT NULL,
	machine TEXT NOT NULL,
	stopped INTEGER NOT NULL,
	created INTEGER NOT NULL
);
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
	if err := s.migrate(path); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func (s *Store) migrate(path string) error {
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("a newer borgy made it: its version is %d, and this borgy knows %d", version, len(migrations))
	}
	if version > 0 && version < len(migrations) {
		if err := s.backup(fmt.Sprintf("%s.v%d", path, version)); err != nil {
			return fmt.Errorf("back it up before an upgrade: %w", err)
		}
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

// backup copies the database to a file, for the borgy before to have it back.
func (s *Store) backup(path string) error {
	tmp := path + ".tmp"
	// SQLite takes a file that is there only if it is empty, and nobody else may read it.
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		return err
	}
	if _, err := s.db.Exec("VACUUM INTO ?", tmp); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return os.Rename(tmp, path)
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
		INSERT INTO jobs (id, account, owner, service, spec, state, machine, stop, exit_code, error, created, started, ended)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.Account, j.Owner, j.Service, string(spec), string(j.State), j.Machine, j.Stop, j.ExitCode, j.Error, millis(j.Created), millis(j.Started), millis(j.Ended))
	return err
}

// Update writes what became of a job.
func (s *Store) Update(ctx context.Context, j job.Job) error {
	given, err := json.Marshal(j.Given)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE jobs SET state = ?, machine = ?, given = ?, stop = ?, exit_code = ?, error = ?, started = ?, ended = ?, remains = ? WHERE id = ?`,
		string(j.State), j.Machine, string(given), j.Stop, j.ExitCode, j.Error, millis(j.Started), millis(j.Ended), j.Remains, j.ID)
	return err
}

const columns = "SELECT id, account, owner, service, spec, state, machine, given, stop, exit_code, error, created, started, ended, remains FROM jobs "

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

// Remaining returns the jobs that ended, and that their machines may have some of.
func (s *Store) Remaining(ctx context.Context) ([]job.Job, error) {
	return s.query(ctx, columns+"WHERE remains ORDER BY seq")
}

// All returns all the jobs, the oldest first.
func (s *Store) All(ctx context.Context) ([]job.Job, error) {
	return s.query(ctx, columns+"ORDER BY seq")
}

// ServiceJobs returns the jobs of a service, the newest first.
func (s *Store) ServiceJobs(ctx context.Context, name string) ([]job.Job, error) {
	// Without the second condition, the index is of no use.
	return s.query(ctx, columns+"WHERE service = ? AND service != '' ORDER BY seq DESC", name)
}

// Delete forgets a job.
func (s *Store) Delete(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM jobs WHERE id = ?", id)
	return err
}

// Services returns the services, the oldest first.
func (s *Store) Services(ctx context.Context) ([]job.Service, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT account, owner, spec, machine, stopped, created FROM services ORDER BY seq")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var services []job.Service
	for rows.Next() {
		var v job.Service
		var spec string
		var created int64
		if err := rows.Scan(&v.Account, &v.Owner, &spec, &v.Machine, &v.Stopped, &created); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(spec), &v.Spec); err != nil {
			return nil, fmt.Errorf("a service: %w", err)
		}
		v.Created = date(created)
		services = append(services, v)
	}
	return services, rows.Err()
}

// SaveService adds a service, or changes the one that has its name.
func (s *Store) SaveService(ctx context.Context, v job.Service) error {
	spec, err := json.Marshal(v.Spec)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO services (name, account, owner, spec, machine, stopped, created) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET spec = excluded.spec, machine = excluded.machine, stopped = excluded.stopped`,
		v.Spec.Name, v.Account, v.Owner, string(spec), v.Machine, v.Stopped, millis(v.Created))
	return err
}

// RemoveService forgets a service.
func (s *Store) RemoveService(ctx context.Context, name string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM services WHERE name = ?", name)
	return err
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
		var spec, state, given string
		var created, started, ended int64
		if err := rows.Scan(&j.ID, &j.Account, &j.Owner, &j.Service, &spec, &state, &j.Machine, &given, &j.Stop, &j.ExitCode, &j.Error, &created, &started, &ended, &j.Remains); err != nil {
			return nil, err
		}
		if err := errors.Join(json.Unmarshal([]byte(spec), &j.Spec), json.Unmarshal([]byte(given), &j.Given)); err != nil {
			return nil, fmt.Errorf("job %s: %w", j.ID, err)
		}
		j.State = job.State(state)
		j.Created, j.Started, j.Ended = date(created), date(started), date(ended)
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// Machine is a machine that the leader knows.
type Machine struct {
	Name string
	// Key is its key's fingerprint, or empty for the leader's own machine.
	Key string
	// Capabilities are those that people added.
	Capabilities []string
	// Volumes are the directories of its volumes, by name.
	Volumes map[string]string
	// Paused has it get no more jobs.
	Paused bool
	// Info is what it had when it last said.
	Info runner.Info
}

// Machines returns the machines, the oldest first.
func (s *Store) Machines(ctx context.Context) ([]Machine, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name, key, capabilities, volumes, paused, info FROM machines ORDER BY seq")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var machines []Machine
	for rows.Next() {
		var m Machine
		var capabilities, volumes, info string
		if err := rows.Scan(&m.Name, &m.Key, &capabilities, &volumes, &m.Paused, &info); err != nil {
			return nil, err
		}
		if err := errors.Join(json.Unmarshal([]byte(capabilities), &m.Capabilities), json.Unmarshal([]byte(volumes), &m.Volumes), json.Unmarshal([]byte(info), &m.Info)); err != nil {
			return nil, fmt.Errorf("machine %s: %w", m.Name, err)
		}
		machines = append(machines, m)
	}
	return machines, rows.Err()
}

// SaveMachine adds a machine, or changes the one that has its key.
func (s *Store) SaveMachine(ctx context.Context, m Machine) error {
	capabilities, err := json.Marshal(m.Capabilities)
	if err != nil {
		return err
	}
	volumes, err := json.Marshal(m.Volumes)
	if err != nil {
		return err
	}
	info, err := json.Marshal(m.Info)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO machines (name, key, capabilities, volumes, paused, info) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET capabilities = excluded.capabilities, volumes = excluded.volumes, paused = excluded.paused, info = excluded.info`,
		m.Name, m.Key, string(capabilities), string(volumes), m.Paused, string(info))
	return err
}

// RemoveMachine removes a machine.
func (s *Store) RemoveMachine(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM machines WHERE key = ?", key)
	return err
}

// Client is a machine whose commands may go to the cluster.
type Client struct {
	Name string
	// Key is its key's fingerprint.
	Key   string
	Added time.Time
}

// Clients returns the clients, the oldest first.
func (s *Store) Clients(ctx context.Context) ([]Client, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name, key, added FROM clients ORDER BY seq")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var clients []Client
	for rows.Next() {
		var c Client
		var added int64
		if err := rows.Scan(&c.Name, &c.Key, &added); err != nil {
			return nil, err
		}
		c.Added = date(added)
		clients = append(clients, c)
	}
	return clients, rows.Err()
}

// AddClient adds a client.
func (s *Store) AddClient(ctx context.Context, c Client) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO clients (name, key, added) VALUES (?, ?, ?)", c.Name, c.Key, millis(c.Added))
	return err
}

// RemoveClient removes a client.
func (s *Store) RemoveClient(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM clients WHERE key = ?", key)
	return err
}

// Listen returns the address that the leader listens on for machines, or nothing if it doesn't.
func (s *Store) Listen(ctx context.Context) (address string, err error) {
	return address, s.db.QueryRowContext(ctx, "SELECT listen FROM cluster").Scan(&address)
}

// SetListen has the leader listen on another address.
func (s *Store) SetListen(ctx context.Context, address string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE cluster SET listen = ?", address)
	return err
}

// Upgrades says if the leader upgrades its machines by itself.
func (s *Store) Upgrades(ctx context.Context) (on bool, err error) {
	return on, s.db.QueryRowContext(ctx, "SELECT upgrades FROM cluster").Scan(&on)
}

// SetUpgrades has the leader upgrade its machines by itself, or not.
func (s *Store) SetUpgrades(ctx context.Context, on bool) error {
	_, err := s.db.ExecContext(ctx, "UPDATE cluster SET upgrades = ?", on)
	return err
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
