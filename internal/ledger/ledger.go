// Package ledger keeps the coordinator's records in SQLite: workers, tasks, and every attempt.
package ledger

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	_ "modernc.org/sqlite" // the database

	"github.com/gotry-io/tugg/internal/api"
	"github.com/gotry-io/tugg/internal/engine"
	"github.com/gotry-io/tugg/internal/runner"
)

// A Ledger is a database.
type Ledger struct{ db *sql.DB }

// ErrUnknown is returned for what is not recorded.
var ErrUnknown = errors.New("there is no record of it")

// ErrDeleted is one, returned for a task that there was.
var ErrDeleted = fmt.Errorf("%w any more, because it was deleted to make room for newer ones", ErrUnknown)

// The migrations bring a database to the present form. One that was released is not changed.
var migrations = []string{`
CREATE TABLE workers (
	name TEXT PRIMARY KEY,
	record TEXT NOT NULL
) STRICT;
CREATE TABLE images (
	name TEXT NOT NULL,
	architecture TEXT NOT NULL,
	pinned TEXT NOT NULL,
	user TEXT NOT NULL,
	PRIMARY KEY (name, architecture)
) STRICT;
CREATE TABLE tasks (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	key TEXT NOT NULL UNIQUE,
	request TEXT NOT NULL,
	record TEXT NOT NULL,
	canceled INTEGER NOT NULL DEFAULT 0,
	ended INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX tasks_open ON tasks (ended) WHERE ended = 0;
CREATE TABLE attempts (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	task INTEGER NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
	project TEXT NOT NULL,
	name TEXT NOT NULL,
	step TEXT NOT NULL,
	worker TEXT NOT NULL,
	memory INTEGER NOT NULL,
	slot INTEGER NOT NULL,
	state TEXT NOT NULL,
	ending TEXT
) STRICT;
CREATE INDEX attempts_task ON attempts (task, name);
CREATE INDEX attempts_measured ON attempts (project, name, id) WHERE state = 'done';
CREATE TABLE environments (
	worker TEXT NOT NULL,
	id TEXT NOT NULL,
	used INTEGER NOT NULL,
	PRIMARY KEY (worker, id)
) STRICT;
`, `
CREATE TABLE kept (
	worker TEXT NOT NULL,
	kind TEXT NOT NULL,
	id TEXT NOT NULL,
	used INTEGER NOT NULL, -- milliseconds
	size INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (worker, kind, id)
) STRICT;
INSERT INTO kept (worker, kind, id, used) SELECT worker, 'environment', id, used * 1000 FROM environments;
DROP TABLE environments;
CREATE TABLE freed (
	worker TEXT NOT NULL,
	at INTEGER NOT NULL, -- milliseconds
	size INTEGER NOT NULL
) STRICT;
-- Without it, listing what is over reads every request, and they are the largest part of the records.
CREATE INDEX tasks_over ON tasks (id, record ->> '$.ended', octet_length(request) + octet_length(record)) WHERE ended = 1;
`}

// Open opens the database, or makes it.
func Open(path string) (*Ledger, error) {
	// FULL: what is recorded as done is still there after a power cut.
	options := url.Values{"_pragma": {"journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(1)", "busy_timeout(5000)", "cache_size(-2000)"}}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?"+options.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	l := &Ledger{db: db}
	if err := l.migrate(); err != nil {
		return nil, errors.Join(fmt.Errorf("opening the records in %s: %w", path, err), db.Close())
	}
	return l, nil
}

// Close closes the database.
func (l *Ledger) Close() error { return l.db.Close() }

func (l *Ledger) migrate() error {
	return l.transaction(func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version > len(migrations) {
			return errors.New("a newer version of tugg has written them")
		}
		for _, m := range migrations[version:] {
			if _, err := tx.Exec(m); err != nil {
				return err
			}
		}
		_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", len(migrations)))
		return err
	})
}

func (l *Ledger) transaction(do func(*sql.Tx) error) error {
	tx, err := l.db.Begin()
	if err != nil {
		return err
	}
	if err := do(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

func encode(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // records consist of types that can always be encoded
	}
	return string(b)
}

// A Worker is a machine and what tugg knows of it.
type Worker struct {
	Name          string   `json:"-"`
	Address       string   `json:"address"`           // for ssh, or that of the coordinator's own machine
	Socket        string   `json:"socket,omitempty"`  // of its engine
	Command       []string `json:"command,omitempty"` // or how the engine is reached without it
	Engine        string   `json:"engine"`            // which one it is
	Architecture  string   `json:"architecture"`
	Speed         float64  `json:"speed"`                 // of one processor, compared with others
	MeasuredBy    string   `json:"measured_by,omitempty"` // the runner that has measured the speed
	HasProcessors int      `json:"has_processors"`
	HasMemory     int64    `json:"has_memory"`

	// What tugg uses there, unless the owner says something else. For the whole machine, Said has what the
	// owner said last.
	UsualProcessors int   `json:"processors"`
	UsualMemory     int64 `json:"memory"`
	Said            Said  `json:"said,omitzero"`

	// A Mac offers its own system under accounts that tugg has there. Each of them is a worker of its
	// own here, because it has its own files and runs one step at a time. What starts machines with macOS there
	// is another one.
	System string   `json:"system,omitempty"` // of its steps, as an engine names it; Linux if it is empty
	Beside string   `json:"beside,omitempty"` // the worker that has the same machine, and shares what its owner gives
	Host   string   `json:"host,omitempty"`   // the address that the owner has given, where Address names the account
	Images []string `json:"images,omitempty"` // that are a part of the machine
	Note   string   `json:"note,omitempty"`   // about them, for its owner

	// Virtual is the memory that virtual machines have there, unless the owner says something else. It is zero
	// if the machine cannot start any. Number tells them apart. They are made from the record of their machine,
	// and have none of their own.
	Virtual int64 `json:"virtual,omitempty"`
	Number  int   `json:"-"`
}

// Said is what an owner says about a machine. What is zero was not said.
type Said struct {
	Processors int      `json:"processors,omitempty"` // that tugg may use
	Memory     int64    `json:"memory,omitempty"`     // that tugg may use
	Disk       int64    `json:"disk,omitempty"`       // that tugg may fill with what it keeps
	Labels     []string `json:"labels,omitempty"`
}

// Equal says whether two say the same.
func (s Said) Equal(other Said) bool {
	return s.Processors == other.Processors && s.Memory == other.Memory && s.Disk == other.Disk && slices.Equal(s.Labels, other.Labels)
}

// OnMac says whether steps run on macOS: on the Mac itself, or in machines.
func (w Worker) OnMac() bool { return w.IsAccount() || w.HasMacs() }

// IsAccount says whether steps run on the Mac itself, under an account of tugg's.
func (w Worker) IsAccount() bool { return w.System == engine.MacOS }

// HasMacs says whether each step gets a machine with macOS.
func (w Worker) HasMacs() bool { return w.System == engine.MacOSMachine }

// Machine is the name that people know. All accounts and virtual machines on a Mac have the same.
func (w Worker) Machine() string { return cmp.Or(w.Beside, w.Name) }

// SetWorker records a worker, or changes it.
func (l *Ledger) SetWorker(w Worker) error {
	_, err := l.db.Exec("INSERT INTO workers (name, record) VALUES (?, ?) ON CONFLICT (name) DO UPDATE SET record = excluded.record", w.Name, encode(w))
	return err
}

// SetMeasured records what a new version of the runner has found out about a worker, unless its name stands for
// another machine by now.
func (l *Ledger) SetMeasured(w Worker) error {
	_, err := l.db.Exec("UPDATE workers SET record = json_set(record, '$.speed', ?, '$.measured_by', ?, '$.virtual', ?) WHERE name = ? AND record ->> '$.engine' = ?", w.Speed, w.MeasuredBy, w.Virtual, w.Name, w.Engine)
	return err
}

// SetSaid records what the owner of a machine says now.
func (l *Ledger) SetSaid(name string, said Said) error {
	_, err := l.db.Exec("UPDATE workers SET record = json_set(record, '$.said', json(?)) WHERE name = ?", encode(said), name)
	return err
}

// RemoveWorker forgets a worker. Nobody will know how its attempts without a result have ended,
// nor whether those that may have begun have used the network.
func (l *Ledger) RemoveWorker(name string) error {
	return l.transaction(func(tx *sql.Tx) error {
		unknown := encode(runner.Ending{Network: runner.Network{Unwatched: "its worker was removed"}})
		if _, err := tx.Exec("UPDATE attempts SET ending = CASE state WHEN 'begun' THEN ? END, state = 'lost' WHERE worker = ? AND state IN ('prepared', 'begun')", unknown, name); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM workers WHERE name = ?", name)
		_, err2 := tx.Exec("DELETE FROM kept WHERE worker = ?", name)
		_, err3 := tx.Exec("DELETE FROM freed WHERE worker = ?", name)
		return errors.Join(err, err2, err3)
	})
}

// Workers lists them by name.
func (l *Ledger) Workers() ([]Worker, error) {
	return query(l.db, "SELECT name, record FROM workers ORDER BY name", func(rows *sql.Rows) (Worker, error) {
		var name, record string
		var w Worker
		if err := rows.Scan(&name, &record); err != nil {
			return w, err
		}
		err := json.Unmarshal([]byte(record), &w)
		w.Name = name
		return w, err
	})
}

// A source is a database, or a transaction in it.
type source interface {
	QueryContext(ctx context.Context, text string, args ...any) (*sql.Rows, error)
}

func query[T any](db source, text string, read func(*sql.Rows) (T, error), args ...any) ([]T, error) {
	rows, err := db.QueryContext(context.Background(), text, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []T
	for rows.Next() {
		one, err := read(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, one)
	}
	return all, rows.Err()
}

// An Image is what a tag stood for when it was looked up.
type Image struct{ Pinned, User string }

// Image returns what is recorded for a tag.
func (l *Ledger) Image(name, architecture string) (Image, error) {
	var i Image
	err := l.db.QueryRow("SELECT pinned, user FROM images WHERE name = ? AND architecture = ?", name, architecture).Scan(&i.Pinned, &i.User)
	if errors.Is(err, sql.ErrNoRows) {
		return i, ErrUnknown
	}
	return i, err
}

// SetImage records what a tag stands for.
func (l *Ledger) SetImage(name, architecture string, i Image) error {
	_, err := l.db.Exec("INSERT INTO images (name, architecture, pinned, user) VALUES (?, ?, ?, ?) ON CONFLICT DO UPDATE SET pinned = excluded.pinned, user = excluded.user", name, architecture, i.Pinned, i.User)
	return err
}

// NewTask records a task that waits. If the request has come before, it returns the task that
// was made then, and false.
func (l *Ledger) NewTask(r api.Request) (t api.Task, first bool, err error) {
	t = api.Task{Project: r.Name, Command: r.Command, In: r.Environment.Name, State: api.Waiting, Created: time.Now().UTC()}
	err = l.transaction(func(tx *sql.Tx) error {
		result, err := tx.Exec("INSERT INTO tasks (key, request, record) VALUES (?, ?, ?) ON CONFLICT (key) DO NOTHING", r.Key, encode(r), encode(t))
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n == 1 {
			first = n == 1
			t.ID, _ = result.LastInsertId()
			return err
		}
		all, err := query(tx, "SELECT id, record FROM tasks WHERE key = ?", readTask, r.Key)
		if err == nil {
			t = all[0]
		}
		return err
	})
	return t, first, err
}

// SetTask records where a task is that has not ended.
func (l *Ledger) SetTask(t api.Task) error {
	_, err := l.db.Exec("UPDATE tasks SET record = ? WHERE id = ? AND ended = 0", encode(t), t.ID)
	return err
}

// EndTask records how a task has ended. In the same moment, its attempts without a result
// become lost, so nothing goes on for a task that is over. It returns those.
func (l *Ledger) EndTask(t api.Task) (open []Attempt, err error) {
	err = l.transaction(func(tx *sql.Tx) error {
		if open, err = query(tx, attemptColumns+"WHERE task = ? AND state IN ('prepared', 'begun') ORDER BY id", readAttempt, t.ID); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE attempts SET state = 'lost' WHERE task = ? AND state IN ('prepared', 'begun')", t.ID); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE tasks SET record = ?, ended = 1 WHERE id = ? AND ended = 0", encode(t), t.ID)
		return err
	})
	return open, err
}

// CancelTask records that a task is to be ended.
func (l *Ledger) CancelTask(id int64) error {
	result, err := l.db.Exec("UPDATE tasks SET canceled = 1 WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrUnknown)
	}
	return nil
}

// Canceled says whether a task is to be ended.
func (l *Ledger) Canceled(id int64) (canceled bool, err error) {
	err = l.db.QueryRow("SELECT canceled FROM tasks WHERE id = ?", id).Scan(&canceled)
	return canceled, err
}

func readTask(rows *sql.Rows) (api.Task, error) {
	var id int64
	var record string
	var t api.Task
	if err := rows.Scan(&id, &record); err != nil {
		return t, err
	}
	err := json.Unmarshal([]byte(record), &t)
	t.ID = id
	return t, err
}

// Task returns one task.
func (l *Ledger) Task(id int64) (api.Task, error) {
	all, err := query(l.db, "SELECT id, record FROM tasks WHERE id = ?", readTask, id)
	if err != nil {
		return api.Task{}, err
	}
	if len(all) > 0 {
		return all[0], nil
	}
	var last int64 // that was ever given
	if err := l.db.QueryRow("SELECT coalesce(max(seq), 0) FROM sqlite_sequence WHERE name = 'tasks'").Scan(&last); err != nil {
		return api.Task{}, err
	}
	if id > 0 && id <= last {
		return api.Task{}, ErrDeleted
	}
	return api.Task{}, ErrUnknown
}

// Tasks returns the latest tasks and all that have not ended, the newest first.
func (l *Ledger) Tasks(limit int) ([]api.Task, error) {
	return query(l.db, "SELECT id, record FROM tasks WHERE ended = 0 OR id IN (SELECT id FROM tasks ORDER BY id DESC LIMIT ?) ORDER BY id DESC", readTask, limit)
}

// Open returns the tasks that have not ended, the oldest first.
func (l *Ledger) Open() ([]api.Task, error) {
	return query(l.db, "SELECT id, record FROM tasks WHERE ended = 0 ORDER BY id", readTask)
}

// Request returns what a task was asked to do.
func (l *Ledger) Request(task int64) (api.Request, error) {
	var text string
	var r api.Request
	if err := l.db.QueryRow("SELECT request FROM tasks WHERE id = ?", task).Scan(&text); err != nil {
		return r, err
	}
	err := json.Unmarshal([]byte(text), &r)
	return r, err
}

// An Attempt is one run of a step.
type Attempt struct {
	ID      int64
	Task    int64
	Project string
	Name    string // of the step, for finding what earlier runs used
	Step    string // its identity
	Worker  string
	Memory  int64 // that it can use, or could at its end; what the engine has is not more
	Slot    int   // which of the directories that one attempt uses at a time, from 1; zero for none
	State   AttemptState
	Ending  *runner.Ending
}

// AttemptState says what is known of an attempt.
type AttemptState string

// The states of attempts.
const (
	Prepared AttemptState = "prepared" // the engine was not asked to start it
	Begun    AttemptState = "begun"
	Done     AttemptState = "done" // there is a record of its ending
	Lost     AttemptState = "lost" // there is none, and Ending has only what is known of the network
)

// NewAttempt records an attempt before anything of it is on the worker. With slot, it gets one
// that no attempt of the project on this worker has: the one that this step had last, or the
// first.
func (l *Ledger) NewAttempt(a Attempt, slot bool) (Attempt, error) {
	a.State, a.Slot = Prepared, 0
	err := l.transaction(func(tx *sql.Tx) error {
		if slot {
			if err := tx.QueryRow(`WITH taken AS (SELECT slot FROM attempts WHERE worker = ?1 AND project = ?2 AND state IN ('prepared', 'begun'))
				SELECT coalesce(
					(SELECT slot FROM (SELECT slot FROM attempts WHERE worker = ?1 AND project = ?2 AND name = ?3 AND slot > 0 ORDER BY id DESC LIMIT 1) WHERE slot NOT IN taken),
					(SELECT min(slot) + 1 FROM (SELECT 0 AS slot UNION SELECT slot FROM taken) WHERE slot + 1 NOT IN taken))`,
				a.Worker, a.Project, a.Name).Scan(&a.Slot); err != nil {
				return err
			}
		}
		result, err := tx.Exec("INSERT INTO attempts (task, project, name, step, worker, memory, slot, state) VALUES (?, ?, ?, ?, ?, ?, ?, ?)", a.Task, a.Project, a.Name, a.Step, a.Worker, a.Memory, a.Slot, a.State)
		if err != nil {
			return err
		}
		a.ID, err = result.LastInsertId()
		return err
	})
	return a, err
}

// BeginAttempt records that the engine is about to be asked to start an attempt with this limit.
func (l *Ledger) BeginAttempt(id, memory int64) error {
	_, err := l.db.Exec("UPDATE attempts SET state = ?, memory = ? WHERE id = ? AND state IN (?, ?)", Begun, memory, id, Prepared, Begun)
	return err
}

// LimitAttempt records another limit of memory for an attempt that has begun.
func (l *Ledger) LimitAttempt(id, memory int64) error {
	_, err := l.db.Exec("UPDATE attempts SET memory = ? WHERE id = ? AND state = ?", memory, id, Begun)
	return err
}

// EndAttempt records the result of an attempt that has none. It reports whether this was the
// first result.
func (l *Ledger) EndAttempt(id int64, state AttemptState, ending *runner.Ending) (bool, error) {
	var text any
	if ending != nil {
		text = encode(ending)
	}
	result, err := l.db.Exec("UPDATE attempts SET state = ?, ending = ? WHERE id = ? AND state IN (?, ?)", state, text, id, Prepared, Begun)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

const attemptColumns = "SELECT id, task, project, name, step, worker, memory, slot, state, ending FROM attempts "

func readAttempt(rows *sql.Rows) (Attempt, error) {
	var a Attempt
	var ending sql.NullString
	if err := rows.Scan(&a.ID, &a.Task, &a.Project, &a.Name, &a.Step, &a.Worker, &a.Memory, &a.Slot, &a.State, &ending); err != nil {
		return a, err
	}
	if !ending.Valid {
		return a, nil
	}
	a.Ending = &runner.Ending{}
	return a, json.Unmarshal([]byte(ending.String), a.Ending)
}

// Attempts returns the attempts of a task at the step with this name, the oldest first. They can
// have been made in different environments: a tag of an image can be looked up again meanwhile,
// and another worker can have another architecture.
func (l *Ledger) Attempts(task int64, name string) ([]Attempt, error) {
	return query(l.db, attemptColumns+"WHERE task = ? AND name = ? ORDER BY id", readAttempt, task, name)
}

// Active returns the attempts on a worker that have no result.
func (l *Ledger) Active(worker string) ([]Attempt, error) {
	return query(l.db, attemptColumns+"WHERE worker = ? AND state IN ('prepared', 'begun') ORDER BY id", readAttempt, worker)
}

// Going returns the attempt of a task that has no result; without one, the attempt has no worker.
func (l *Ledger) Going(task int64) (Attempt, error) {
	all, err := query(l.db, attemptColumns+"WHERE task = ? AND state IN ('prepared', 'begun') ORDER BY id DESC LIMIT 1", readAttempt, task)
	if err != nil || len(all) == 0 {
		return Attempt{}, err
	}
	return all[0], nil
}

// Measured returns the last attempts at a step of this name that have a record, the newest
// first: those on a worker, or with "" those on any.
func (l *Ledger) Measured(project, name, worker string, limit int) ([]Attempt, error) {
	return query(l.db, attemptColumns+"WHERE project = ? AND name = ? AND (? = '' OR worker = ?) AND state = 'done' ORDER BY id DESC LIMIT ?",
		readAttempt, project, name, worker, worker, limit)
}

// Runs returns the last attempts at a step of this name that have a record, on any worker, the
// newest first: either those that were the first on their worker, or the others.
func (l *Ledger) Runs(project, name string, first bool, limit int) ([]Attempt, error) {
	return query(l.db, attemptColumns+`AS a WHERE project = ? AND name = ? AND state = 'done' AND ? = NOT EXISTS (
		SELECT 1 FROM attempts WHERE project = a.project AND name = a.name AND worker = a.worker AND state = 'done' AND id < a.id) ORDER BY id DESC LIMIT ?`,
		readAttempt, project, name, first, limit)
}

// A Kept is something that stays on a worker for later steps.
type Kept struct {
	Worker string
	engine.Item
	Used time.Time
}

// Use notes that a step uses these on a worker now, in the order in which they were made. What was made from
// another counts as used a moment before it, and so goes first.
func (l *Ledger) Use(worker string, items []engine.Item) error {
	now := time.Now().UnixMilli()
	return l.transaction(func(tx *sql.Tx) error {
		for i, one := range items {
			if _, err := tx.Exec("INSERT INTO kept (worker, kind, id, used) VALUES (?, ?, ?, ?) ON CONFLICT DO UPDATE SET used = excluded.used", worker, one.Kind, one.ID, now-int64(i)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Weighed records everything that a worker had at a time, with its size. What was not known counts as used then,
// and what is not there any more is forgotten. What steps needed at that time stays, because it can be in the making.
func (l *Ledger) Weighed(worker string, items, needed []engine.Item, at time.Time) error {
	return l.transaction(func(tx *sql.Tx) error {
		there := map[engine.Item]bool{}
		for _, one := range needed {
			there[engine.Item{Kind: one.Kind, ID: one.ID}] = true
		}
		for _, one := range items {
			there[engine.Item{Kind: one.Kind, ID: one.ID}] = true
			if _, err := tx.Exec("INSERT INTO kept (worker, kind, id, used, size) VALUES (?, ?, ?, ?, ?) ON CONFLICT DO UPDATE SET size = excluded.size", worker, one.Kind, one.ID, at.UnixMilli(), one.Size); err != nil {
				return err
			}
		}
		before, err := query(tx, keptColumns+"WHERE worker = ? AND used < ?", readKept, worker, at.UnixMilli())
		for _, one := range before {
			if !there[engine.Item{Kind: one.Kind, ID: one.ID}] {
				_, gone := tx.Exec(forget, worker, one.Kind, one.ID)
				err = errors.Join(err, gone)
			}
		}
		return err
	})
}

const (
	keptColumns = "SELECT worker, kind, id, size, used FROM kept "
	forget      = "DELETE FROM kept WHERE worker = ? AND kind = ? AND id = ?"
)

func readKept(rows *sql.Rows) (k Kept, err error) {
	var used int64
	err = rows.Scan(&k.Worker, &k.Kind, &k.ID, &k.Size, &used)
	k.Used = time.UnixMilli(used)
	return k, err
}

// Kept returns what stays on a worker.
func (l *Ledger) Kept(worker string) ([]Kept, error) {
	return query(l.db, keptColumns+"WHERE worker = ?", readKept, worker)
}

// HasEnvironment says whether an environment was made on a worker, or is being made.
func (l *Ledger) HasEnvironment(worker, id string) (bool, error) {
	all, err := query(l.db, keptColumns+"WHERE worker = ? AND kind = ? AND id = ?", readKept, worker, engine.KindEnvironment, id)
	return len(all) > 0, err
}

// Forget notes that something was deleted on a worker.
func (l *Ledger) Forget(k Kept) error {
	_, err := l.db.Exec(forget, k.Worker, k.Kind, k.ID)
	return err
}

// Free notes that so much was deleted on a worker now, and forgets what was before a time.
func (l *Ledger) Free(worker string, size int64, since time.Time) error {
	_, err := l.db.Exec("DELETE FROM freed WHERE at < ?", since.UnixMilli())
	_, err2 := l.db.Exec("INSERT INTO freed (worker, at, size) VALUES (?, ?, ?)", worker, time.Now().UnixMilli(), size)
	return errors.Join(err, err2)
}

// Freed is how much was deleted on a worker since a time.
func (l *Ledger) Freed(worker string, since time.Time) (size int64, err error) {
	err = l.db.QueryRow("SELECT coalesce(sum(size), 0) FROM freed WHERE worker = ? AND at >= ?", worker, since.UnixMilli()).Scan(&size)
	return size, err
}

// An Ended is a task that is over, and what its records take.
type Ended struct {
	ID   int64
	At   time.Time
	Size int64
}

// EndedTasks returns the tasks that are over, the oldest first.
func (l *Ledger) EndedTasks() ([]Ended, error) {
	return query(l.db, "SELECT id, record ->> '$.ended', octet_length(request) + octet_length(record) FROM tasks WHERE ended = 1 ORDER BY id", func(rows *sql.Rows) (e Ended, err error) {
		var at string
		if err := rows.Scan(&e.ID, &at, &e.Size); err != nil {
			return e, err
		}
		e.At, err = time.Parse(time.RFC3339, at)
		return e, err
	})
}

// DeleteTask forgets a task that is over, with its attempts.
func (l *Ledger) DeleteTask(id int64) error {
	_, err := l.db.Exec("DELETE FROM tasks WHERE id = ? AND ended = 1", id)
	return err
}

// Size is how much the records take. A file that was once larger has room for new ones.
func (l *Ledger) Size() (bytes int64, err error) {
	err = l.db.QueryRow("SELECT (page_count - freelist_count) * page_size FROM pragma_page_count, pragma_freelist_count, pragma_page_size").Scan(&bytes)
	return bytes, err
}
