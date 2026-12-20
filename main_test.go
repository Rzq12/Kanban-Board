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
	path := filepath.Join(t.TempDir(), "data.json")
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	return &testServer{t: t, h: newMux(store), path: path}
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

func TestDataPersists(t *testing.T) {
	s := newTestServer(t)
	s.createTicket(map[string]any{"title": "Tersimpan"})

	store, err := openStore(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.data.Tickets) != 1 || store.data.Tickets[0].Title != "Tersimpan" {
		t.Errorf("data tidak terbaca ulang dari file: %+v", store.data.Tickets)
	}
	if _, err := os.Stat(s.path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("file sementara tertinggal: %v", err)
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
