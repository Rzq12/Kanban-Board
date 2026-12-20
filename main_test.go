package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
