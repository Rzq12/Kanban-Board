package main

// Storage: SQLite through modernc.org/sqlite, a pure Go driver, so the binary
// still builds without cgo. The board lives in memory for reads; every write
// request saves only the rows that changed, in one transaction.

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const schemaVersion = 2

const schema = `
CREATE TABLE workspaces (
	id       TEXT PRIMARY KEY,
	name     TEXT NOT NULL,
	position INTEGER NOT NULL
);
CREATE TABLE tickets (
	id           TEXT PRIMARY KEY,
	workspace_id TEXT NOT NULL REFERENCES workspaces(id),
	project      TEXT NOT NULL,
	title        TEXT NOT NULL,
	description  TEXT NOT NULL,
	risk         TEXT NOT NULL CHECK (risk IN ('low', 'medium', 'high')),
	approved     INTEGER NOT NULL,
	ai_allowed   INTEGER NOT NULL DEFAULT 0,
	repo         TEXT NOT NULL DEFAULT '',
	status       TEXT NOT NULL CHECK (status IN ('backlog', 'in_progress', 'pending', 'testing', 'done')),
	ord          REAL NOT NULL,
	created_at   TEXT NOT NULL,
	updated_at   TEXT NOT NULL
);
CREATE INDEX tickets_board ON tickets(workspace_id, status, ord);
CREATE TABLE criteria (
	ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
	position  INTEGER NOT NULL,
	text      TEXT NOT NULL,
	done      INTEGER NOT NULL,
	PRIMARY KEY (ticket_id, position)
);
CREATE TABLE sessions (
	id         TEXT PRIMARY KEY,
	ticket_id  TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
	position   INTEGER NOT NULL,
	parent_id  TEXT NOT NULL,
	agent      TEXT NOT NULL,
	status     TEXT NOT NULL,
	note       TEXT NOT NULL,
	started_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX sessions_ticket ON sessions(ticket_id, position);
`

// migrations[i] moves a database from schema version i+1 to i+2.
var migrations = []string{
	`ALTER TABLE tickets ADD COLUMN ai_allowed INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE tickets ADD COLUMN repo TEXT NOT NULL DEFAULT '';`,
}

type Store struct {
	mu    sync.Mutex
	db    *sql.DB
	data  Data
	saved snapshot
}

// snapshot records what the database holds, per row group, so save can skip
// everything that did not change since the last commit.
type snapshot struct {
	workspaces map[string][]byte
	tickets    map[string][]byte
}

func (s *Store) snapshot() snapshot {
	snap := snapshot{map[string][]byte{}, map[string][]byte{}}
	for i, w := range s.data.Workspaces {
		snap.workspaces[w.ID], _ = json.Marshal([]any{w.Name, i})
	}
	for _, t := range s.data.Tickets {
		snap.tickets[t.ID], _ = json.Marshal(t)
	}
	return snap
}

func openStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	// One connection: the store already serialises access, and SQLite allows one writer anyway.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("buka database %s: %w", path, err)
	}
	if err := s.load(); err != nil {
		db.Close()
		return nil, err
	}
	if len(s.data.Workspaces) == 0 {
		s.data.Workspaces = []Workspace{{ID: "personal", Name: "Personal"}}
		if err := s.save(); err != nil {
			db.Close()
			return nil, err
		}
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	switch {
	case v == schemaVersion:
		return nil
	case v > schemaVersion:
		return fmt.Errorf("skema versi %d dibuat oleh versi aplikasi yang lebih baru", v)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if v == 0 {
		if _, err := tx.Exec(schema); err != nil {
			return err
		}
	} else {
		for _, m := range migrations[v-1:] {
			if _, err := tx.Exec(m); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

func parseTime(v string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, v)
	return t
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// load replaces the in-memory board with what the database holds.
func (s *Store) load() error {
	d := Data{Workspaces: []Workspace{}, Tickets: []*Ticket{}}

	rows, err := s.db.Query(`SELECT id, name FROM workspaces ORDER BY position`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var w Workspace
		if err := rows.Scan(&w.ID, &w.Name); err != nil {
			rows.Close()
			return err
		}
		d.Workspaces = append(d.Workspaces, w)
	}
	rows.Close()

	byID := map[string]*Ticket{}
	rows, err = s.db.Query(`SELECT id, workspace_id, project, title, description, risk, approved, ai_allowed, repo, status, ord, created_at, updated_at
		FROM tickets ORDER BY created_at, id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		t := &Ticket{Acceptance: []Criterion{}, Sessions: []*Session{}}
		var created, updated string
		if err := rows.Scan(&t.ID, &t.WorkspaceID, &t.Project, &t.Title, &t.Description, &t.Risk, &t.Approved,
			&t.AIAllowed, &t.Repo, &t.Status, &t.Order, &created, &updated); err != nil {
			rows.Close()
			return err
		}
		t.CreatedAt, t.UpdatedAt = parseTime(created), parseTime(updated)
		d.Tickets = append(d.Tickets, t)
		byID[t.ID] = t
	}
	rows.Close()

	rows, err = s.db.Query(`SELECT ticket_id, text, done FROM criteria ORDER BY ticket_id, position`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var c Criterion
		if err := rows.Scan(&id, &c.Text, &c.Done); err != nil {
			rows.Close()
			return err
		}
		byID[id].Acceptance = append(byID[id].Acceptance, c)
	}
	rows.Close()

	rows, err = s.db.Query(`SELECT ticket_id, id, parent_id, agent, status, note, started_at, updated_at
		FROM sessions ORDER BY ticket_id, position`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, started, updated string
		se := &Session{}
		if err := rows.Scan(&id, &se.ID, &se.ParentID, &se.Agent, &se.Status, &se.Note, &started, &updated); err != nil {
			rows.Close()
			return err
		}
		se.StartedAt, se.UpdatedAt = parseTime(started), parseTime(updated)
		byID[id].Sessions = append(byID[id].Sessions, se)
	}
	rows.Close()

	s.data = d
	s.saved = s.snapshot()
	return nil
}

// save writes the rows that changed since the last save in one transaction.
// If it fails, memory is rolled back to the database so the two never drift apart.
func (s *Store) save() error {
	next := s.snapshot()
	if err := s.write(next); err != nil {
		if lerr := s.load(); lerr != nil {
			log.Printf("gagal memuat ulang database: %v", lerr)
		}
		return fmt.Errorf("gagal menyimpan data: %w", err)
	}
	s.saved = next
	return nil
}

func (s *Store) write(next snapshot) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for i, w := range s.data.Workspaces {
		if bytes.Equal(s.saved.workspaces[w.ID], next.workspaces[w.ID]) {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO workspaces (id, name, position) VALUES (?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET name = excluded.name, position = excluded.position`, w.ID, w.Name, i); err != nil {
			return err
		}
	}
	for id := range s.saved.tickets {
		if _, ok := next.tickets[id]; !ok {
			if _, err := tx.Exec(`DELETE FROM tickets WHERE id = ?`, id); err != nil {
				return err
			}
		}
	}
	for _, t := range s.data.Tickets {
		if bytes.Equal(s.saved.tickets[t.ID], next.tickets[t.ID]) {
			continue
		}
		if err := writeTicket(tx, t); err != nil {
			return err
		}
	}
	// Workspaces go last, after the tickets that referenced them.
	for id := range s.saved.workspaces {
		if _, ok := next.workspaces[id]; !ok {
			if _, err := tx.Exec(`DELETE FROM workspaces WHERE id = ?`, id); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func writeTicket(tx *sql.Tx, t *Ticket) error {
	if _, err := tx.Exec(`INSERT INTO tickets
		(id, workspace_id, project, title, description, risk, approved, ai_allowed, repo, status, ord, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			workspace_id = excluded.workspace_id, project = excluded.project, title = excluded.title,
			description = excluded.description, risk = excluded.risk, approved = excluded.approved,
			ai_allowed = excluded.ai_allowed, repo = excluded.repo, status = excluded.status, ord = excluded.ord, updated_at = excluded.updated_at`,
		t.ID, t.WorkspaceID, t.Project, t.Title, t.Description, t.Risk, t.Approved, t.AIAllowed, t.Repo, t.Status, t.Order,
		formatTime(t.CreatedAt), formatTime(t.UpdatedAt)); err != nil {
		return err
	}
	// Criteria and sessions are small per ticket: replace them as a group.
	for _, q := range []string{`DELETE FROM criteria WHERE ticket_id = ?`, `DELETE FROM sessions WHERE ticket_id = ?`} {
		if _, err := tx.Exec(q, t.ID); err != nil {
			return err
		}
	}
	for i, c := range t.Acceptance {
		if _, err := tx.Exec(`INSERT INTO criteria (ticket_id, position, text, done) VALUES (?, ?, ?, ?)`,
			t.ID, i, c.Text, c.Done); err != nil {
			return err
		}
	}
	for i, se := range t.Sessions {
		if _, err := tx.Exec(`INSERT INTO sessions (id, ticket_id, position, parent_id, agent, status, note, started_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			se.ID, t.ID, i, se.ParentID, se.Agent, se.Status, se.Note, formatTime(se.StartedAt), formatTime(se.UpdatedAt)); err != nil {
			return err
		}
	}
	return nil
}

// importJSON moves a data.json written by v0.1 or v0.2 into an empty database.
func (s *Store) importJSON(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var d Data
	if err := json.Unmarshal(raw, &d); err != nil {
		return 0, fmt.Errorf("baca %s: %w", path, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.data.Tickets) > 0 {
		return 0, errors.New("database sudah berisi tiket; import hanya bisa ke database kosong")
	}
	if len(d.Workspaces) == 0 {
		d.Workspaces = s.data.Workspaces
	}
	if d.Tickets == nil {
		d.Tickets = []*Ticket{}
	}
	for _, t := range d.Tickets {
		if t.Acceptance == nil {
			t.Acceptance = []Criterion{}
		}
		if t.Sessions == nil {
			t.Sessions = []*Session{}
		}
	}
	s.data = d
	return len(d.Tickets), s.save()
}
