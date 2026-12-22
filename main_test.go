package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type testServer struct {
	t    *testing.T
	h    http.Handler
	path string
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kanban.db")
	store := openTestStore(t, path)
	return &testServer{t: t, h: newMux(store), path: path}
}

// openTestStore opens a store that is closed when the test ends; Windows cannot
// remove the temp dir while the database file is still open.
func openTestStore(t *testing.T, path string) *Store {
	t.Helper()
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

// do sends a request and decodes the JSON response into out (if non-nil).
func (s *testServer) do(method, path string, body any, out any) int {
	s.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			s.t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, httptest.NewRequest(method, path, &buf))
	if out != nil && rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			s.t.Fatalf("%s %s: decode %q: %v", method, path, rec.Body.String(), err)
		}
	}
	return rec.Code
}

func (s *testServer) createTicket(fields map[string]any) Ticket {
	s.t.Helper()
	body := map[string]any{"workspaceId": "personal", "title": "Tiket"}
	for k, v := range fields {
		body[k] = v
	}
	var t Ticket
	if code := s.do("POST", "/api/tickets", body, &t); code != http.StatusOK {
		s.t.Fatalf("create ticket: status %d", code)
	}
	return t
}

func TestCreateTicketDefaults(t *testing.T) {
	s := newTestServer(t)
	tk := s.createTicket(map[string]any{
		"acceptance": []map[string]any{{"text": " Inbox tampil "}, {"text": "   "}},
	})
	if tk.Status != "backlog" || tk.Risk != "low" || tk.Project != "unsorted" {
		t.Errorf("defaults salah: status=%q risk=%q project=%q", tk.Status, tk.Risk, tk.Project)
	}
	if len(tk.Acceptance) != 1 || tk.Acceptance[0].Text != "Inbox tampil" {
		t.Errorf("acceptance tidak dibersihkan: %+v", tk.Acceptance)
	}
}

func TestCreateTicketValidation(t *testing.T) {
	s := newTestServer(t)
	cases := map[string]map[string]any{
		"judul kosong":         {"workspaceId": "personal", "title": "  "},
		"risk tidak dikenal":   {"workspaceId": "personal", "title": "x", "risk": "extreme"},
		"status tidak dikenal": {"workspaceId": "personal", "title": "x", "status": "archived"},
		"workspace tidak ada":  {"workspaceId": "nope", "title": "x"},
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if code := s.do("POST", "/api/tickets", body, nil); code != http.StatusBadRequest {
				t.Errorf("status %d, mau 400", code)
			}
		})
	}
}

func TestReviewGate(t *testing.T) {
	s := newTestServer(t)
	tk := s.createTicket(map[string]any{
		"risk":       "high",
		"acceptance": []map[string]any{{"text": "Tes lulus"}},
	})
	move := func() int {
		return s.do("POST", "/api/tickets/"+tk.ID+"/move", map[string]any{"status": "done"}, nil)
	}

	if code := move(); code != http.StatusConflict {
		t.Fatalf("criteria belum terpenuhi: status %d, mau 409", code)
	}

	update := map[string]any{
		"workspaceId": "personal", "title": "Tiket", "risk": "high", "status": "testing",
		"acceptance": []map[string]any{{"text": "Tes lulus", "done": true}},
	}
	if code := s.do("PUT", "/api/tickets/"+tk.ID, update, nil); code != http.StatusOK {
		t.Fatalf("update: status %d", code)
	}
	if code := move(); code != http.StatusConflict {
		t.Fatalf("risk high tanpa approval: status %d, mau 409", code)
	}

	update["approved"] = true
	if code := s.do("PUT", "/api/tickets/"+tk.ID, update, nil); code != http.StatusOK {
		t.Fatalf("approve: status %d", code)
	}
	if code := move(); code != http.StatusOK {
		t.Fatalf("sudah approved: status %d, mau 200", code)
	}
}

func TestLowRiskNeedsNoApproval(t *testing.T) {
	s := newTestServer(t)
	tk := s.createTicket(nil)
	if code := s.do("POST", "/api/tickets/"+tk.ID+"/move", map[string]any{"status": "done"}, nil); code != http.StatusOK {
		t.Fatalf("status %d, mau 200", code)
	}
}

func TestSessionsAndSubAgents(t *testing.T) {
	s := newTestServer(t)
	tk := s.createTicket(nil)

	var lead, sub Session
	if code := s.do("POST", "/api/tickets/"+tk.ID+"/sessions", map[string]any{"agent": "claude"}, &lead); code != http.StatusOK {
		t.Fatalf("lead: status %d", code)
	}
	if code := s.do("POST", "/api/tickets/"+tk.ID+"/sessions", map[string]any{"agent": "antigravity", "parentId": lead.ID}, &sub); code != http.StatusOK {
		t.Fatalf("sub: status %d", code)
	}
	if code := s.do("POST", "/api/tickets/"+tk.ID+"/sessions", map[string]any{"agent": "x", "parentId": "nope"}, nil); code != http.StatusBadRequest {
		t.Errorf("parent tidak valid: status %d, mau 400", code)
	}

	var state Data
	s.do("GET", "/api/state", nil, &state)
	if got := state.Tickets[0].Status; got != "in_progress" {
		t.Errorf("tiket harus pindah ke in_progress saat sesi dimulai, dapat %q", got)
	}

	var patched Session
	if code := s.do("PATCH", "/api/sessions/"+sub.ID, map[string]any{"status": "stuck"}, &patched); code != http.StatusOK || patched.Status != "stuck" {
		t.Errorf("patch: status %d, sesi %q", code, patched.Status)
	}
	if code := s.do("PATCH", "/api/sessions/"+sub.ID, map[string]any{"status": "zzz"}, nil); code != http.StatusBadRequest {
		t.Errorf("status sesi tidak valid: status %d, mau 400", code)
	}
	if code := s.do("PATCH", "/api/sessions/"+sub.ID, nil, nil); code != http.StatusOK {
		t.Errorf("heartbeat tanpa body: status %d, mau 200", code)
	}

	if code := s.do("DELETE", "/api/sessions/"+lead.ID, nil, nil); code != http.StatusNoContent {
		t.Fatalf("hapus lead: status %d", code)
	}
	s.do("GET", "/api/state", nil, &state)
	if sessions := state.Tickets[0].Sessions; len(sessions) != 1 || sessions[0].ParentID != "" {
		t.Errorf("sub-agent harus naik jadi lead setelah parent dihapus: %+v", sessions)
	}
}

// TestDataPersists checks that every field, criterion and session survives a
// reopen of the database, after updates and deletes as well as inserts.
func TestDataPersists(t *testing.T) {
	s := newTestServer(t)
	var ws Workspace
	s.do("POST", "/api/workspaces", map[string]any{"name": "Kantor"}, &ws)
	keep := s.createTicket(map[string]any{
		"title": "Tersimpan", "risk": "high", "project": "api", "description": "spesifikasi",
		"acceptance": []map[string]any{{"text": "a"}, {"text": "b", "done": true}},
	})
	gone := s.createTicket(map[string]any{"title": "Dihapus", "workspaceId": ws.ID})
	var lead Session
	s.do("POST", "/api/tickets/"+keep.ID+"/sessions", map[string]any{"agent": "claude"}, &lead)
	s.do("POST", "/api/tickets/"+keep.ID+"/sessions", map[string]any{"agent": "codex", "parentId": lead.ID, "note": "ui"}, nil)
	s.do("PATCH", "/api/sessions/"+lead.ID, map[string]any{"status": "stuck"}, nil)
	s.do("DELETE", "/api/tickets/"+gone.ID, nil, nil)

	var want Data
	s.do("GET", "/api/state", nil, &want)
	reopened := openTestStore(t, s.path)
	wantJSON, _ := json.Marshal(want)
	gotJSON, _ := json.Marshal(reopened.data)
	if !bytes.Equal(wantJSON, gotJSON) {
		t.Errorf("data berubah setelah dibuka ulang\nmau %s\ndapat %s", wantJSON, gotJSON)
	}
}

func TestSaveFailureRollsBack(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "kanban.db"))
	store.data.Tickets = append(store.data.Tickets, &Ticket{
		ID: "x", WorkspaceID: "personal", Title: "ok", Risk: "low", Status: "backlog",
		Acceptance: []Criterion{}, Sessions: []*Session{},
	})
	if err := store.save(); err != nil {
		t.Fatal(err)
	}
	store.data.Tickets[0].Status = "bogus" // violates the CHECK constraint
	if err := store.save(); err == nil {
		t.Fatal("save harus gagal untuk status yang tidak valid")
	}
	if got := store.data.Tickets[0].Status; got != "backlog" {
		t.Errorf("memori harus kembali ke isi database, status = %q", got)
	}

	var fk int
	store.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk)
	if fk != 1 {
		t.Error("foreign_keys harus aktif")
	}
}

func TestImportJSON(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "data.json")
	os.WriteFile(legacy, []byte(`{
		"workspaces": [{"id": "personal", "name": "Personal"}, {"id": "w2", "name": "Kantor"}],
		"tickets": [{"id": "t1", "workspaceId": "w2", "project": "web", "title": "Lama", "risk": "medium",
			"status": "testing", "order": 1, "acceptance": [{"text": "x", "done": true}],
			"sessions": [{"id": "s1", "agent": "claude", "status": "running", "note": "",
				"startedAt": "2026-12-01T10:00:00Z", "updatedAt": "2026-12-01T10:05:00Z"}],
			"createdAt": "2026-12-01T10:00:00Z", "updatedAt": "2026-12-01T10:05:00Z"}]
	}`), 0o644)

	path := filepath.Join(dir, "kanban.db")
	store := openTestStore(t, path)
	if n, err := store.importJSON(legacy); err != nil || n != 1 {
		t.Fatalf("import: n=%d err=%v", n, err)
	}
	if _, err := store.importJSON(legacy); err == nil {
		t.Error("import kedua ke database yang sudah berisi harus ditolak")
	}

	reopened := openTestStore(t, path)
	if len(reopened.data.Workspaces) != 2 || len(reopened.data.Tickets) != 1 {
		t.Fatalf("hasil import: %+v", reopened.data)
	}
	tk := reopened.data.Tickets[0]
	if tk.Status != "testing" || len(tk.Sessions) != 1 || !tk.Acceptance[0].Done || tk.Sessions[0].UpdatedAt.Minute() != 5 {
		t.Errorf("tiket hasil import tidak lengkap: %+v", tk)
	}
}

// A browser attaches stored basic auth credentials to requests other sites make,
// so writes from another origin must be refused before they reach the store.
func TestRESTRefusesCrossSiteWrites(t *testing.T) {
	s := newTestServer(t)
	send := func(method, path string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://kanban.example.com"+path,
			strings.NewReader(`{"workspaceId":"personal","title":"x","aiAllowed":true}`))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		s.h.ServeHTTP(rec, req)
		return rec
	}
	for _, c := range []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"agent tanpa header browser", nil, http.StatusOK},
		{"board sendiri", map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "https://kanban.example.com"}, http.StatusOK},
		{"board sendiri, browser lama", map[string]string{"Origin": "https://kanban.example.com"}, http.StatusOK},
		{"situs lain", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, http.StatusForbidden},
		{"situs lain, browser lama", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"subdomain lain", map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://blog.example.com"}, http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := send("POST", "/api/tickets", c.headers)
			if rec.Code != c.want {
				t.Fatalf("status %d, mau %d", rec.Code, c.want)
			}
			var e map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
				t.Fatalf("jawaban harus JSON: %q", rec.Body.String())
			}
			if c.want == http.StatusForbidden && e["error"] == nil {
				t.Errorf("jawaban 403 tanpa pesan error: %v", e)
			}
		})
	}
	// Following a link to the board from another site must keep working.
	if rec := send("GET", "/", map[string]string{"Sec-Fetch-Site": "cross-site"}); rec.Code != http.StatusOK {
		t.Errorf("GET lintas situs: status %d, mau 200", rec.Code)
	}
}

// A form opened before an agent moved the ticket must not silently move it back.
func TestUpdateRefusesStaleTicket(t *testing.T) {
	s := newTestServer(t)
	opened := s.createTicket(nil)
	path := "/api/tickets/" + opened.ID
	var moved Ticket
	if code := s.do("POST", path+"/move", map[string]any{"status": "testing"}, &moved); code != http.StatusOK {
		t.Fatalf("move: status %d", code)
	}

	opened.Title = "Judul baru"
	if code := s.do("PUT", path, opened, nil); code != http.StatusConflict {
		t.Fatalf("form lama: status %d, mau 409", code)
	}
	var state Data
	s.do("GET", "/api/state", nil, &state)
	if got := state.Tickets[0]; got.Status != "testing" || got.Title != "Tiket" {
		t.Fatalf("form lama mengubah tiket: %+v", got)
	}

	moved.Title = "Judul baru"
	var saved Ticket
	if code := s.do("PUT", path, moved, &saved); code != http.StatusOK || saved.Title != "Judul baru" || saved.Status != "testing" {
		t.Fatalf("form terbaru: status %d, %+v", code, saved)
	}

	// Clients that never sent updatedAt keep working.
	if code := s.do("PUT", path, map[string]any{"workspaceId": "personal", "title": "y"}, nil); code != http.StatusOK {
		t.Fatalf("tanpa updatedAt: status %d", code)
	}
}

func TestStaticAndVersion(t *testing.T) {
	s := newTestServer(t)
	if code := s.do("GET", "/", nil, nil); code != http.StatusOK {
		t.Errorf("index: status %d", code)
	}
	var v map[string]string
	if code := s.do("GET", "/api/version", nil, &v); code != http.StatusOK || v["version"] == "" {
		t.Errorf("version: status %d, body %v", code, v)
	}
}

func TestTicketAIFields(t *testing.T) {
	s := newTestServer(t)
	d := s.createTicket(nil)
	if d.AIAllowed || d.Repo != "" {
		t.Fatalf("default: %+v", d)
	}
	tk := s.createTicket(map[string]any{"aiAllowed": true, "repo": " Rzq12/money-app "})
	if !tk.AIAllowed || tk.Repo != "Rzq12/money-app" {
		t.Fatalf("dapat %+v", tk)
	}
	var e map[string]string
	code := s.do("POST", "/api/tickets", map[string]any{"workspaceId": "personal", "title": "x", "repo": "bukan repo"}, &e)
	if code != http.StatusBadRequest || e["error"] != "repo harus berformat owner/name" {
		t.Fatalf("status %d %v", code, e)
	}
}

// schemaV1 is the schema v0.3.0 shipped with, before aiAllowed and repo existed.
const schemaV1 = `
CREATE TABLE workspaces (id TEXT PRIMARY KEY, name TEXT NOT NULL, position INTEGER NOT NULL);
CREATE TABLE tickets (
	id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL REFERENCES workspaces(id), project TEXT NOT NULL,
	title TEXT NOT NULL, description TEXT NOT NULL,
	risk TEXT NOT NULL CHECK (risk IN ('low', 'medium', 'high')), approved INTEGER NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('backlog', 'in_progress', 'pending', 'testing', 'done')),
	ord REAL NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE INDEX tickets_board ON tickets(workspace_id, status, ord);
CREATE TABLE criteria (
	ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE, position INTEGER NOT NULL,
	text TEXT NOT NULL, done INTEGER NOT NULL, PRIMARY KEY (ticket_id, position)
);
CREATE TABLE sessions (
	id TEXT PRIMARY KEY, ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
	position INTEGER NOT NULL, parent_id TEXT NOT NULL, agent TEXT NOT NULL, status TEXT NOT NULL,
	note TEXT NOT NULL, started_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE INDEX sessions_ticket ON sessions(ticket_id, position);
INSERT INTO workspaces VALUES ('personal', 'Personal', 0);
INSERT INTO tickets VALUES ('old1', 'personal', 'api', 'Tiket lama', 'spec', 'low', 0, 'backlog', 1,
	'2026-12-20T00:00:00Z', '2026-12-20T00:00:00Z');
PRAGMA user_version = 1;
`

func TestMigrateV1KeepsTickets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kanban.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaV1); err != nil {
		t.Fatal(err)
	}
	db.Close()

	store := openTestStore(t, path)
	if len(store.data.Tickets) != 1 {
		t.Fatalf("tiket lama hilang: %d", len(store.data.Tickets))
	}
	old := *store.data.Tickets[0]
	if old.Title != "Tiket lama" || old.AIAllowed || old.Repo != "" {
		t.Fatalf("tiket lama: %+v", old)
	}

	s := &testServer{t: t, h: newMux(store), path: path}
	body := map[string]any{"workspaceId": "personal", "title": "Tiket lama", "project": "api", "description": "spec",
		"risk": "low", "status": "backlog", "aiAllowed": true, "repo": "Rzq12/test123"}
	if code := s.do("PUT", "/api/tickets/old1", body, nil); code != http.StatusOK {
		t.Fatalf("PUT status %d", code)
	}
	store.Close()
	reopened := openTestStore(t, path)
	if got := reopened.data.Tickets[0]; !got.AIAllowed || got.Repo != "Rzq12/test123" {
		t.Fatalf("setelah dibuka ulang: %+v", got)
	}
}
