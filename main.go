package main

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

var (
	validStatus  = map[string]bool{"backlog": true, "in_progress": true, "pending": true, "testing": true, "done": true}
	validRisk    = map[string]bool{"low": true, "medium": true, "high": true}
	validSession = map[string]bool{"running": true, "stuck": true, "done": true, "failed": true}
)

type Workspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Criterion struct {
	Text string `json:"text"`
	Done bool   `json:"done"`
}

type Session struct {
	ID        string    `json:"id"`
	Agent     string    `json:"agent"`
	ParentID  string    `json:"parentId,omitempty"`
	Status    string    `json:"status"`
	Note      string    `json:"note"`
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type Ticket struct {
	ID          string      `json:"id"`
	WorkspaceID string      `json:"workspaceId"`
	Project     string      `json:"project"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Acceptance  []Criterion `json:"acceptance"`
	Risk        string      `json:"risk"`
	Approved    bool        `json:"approved"`
	Status      string      `json:"status"`
	Order       float64     `json:"order"`
	Sessions    []*Session  `json:"sessions"`
	CreatedAt   time.Time   `json:"createdAt"`
	UpdatedAt   time.Time   `json:"updatedAt"`
}

// readyForDone is the review gate: acceptance criteria must all be met, and
// medium/high risk tickets also need a human approval.
func (t *Ticket) readyForDone() error {
	for _, c := range t.Acceptance {
		if !c.Done {
			return conflict("acceptance criteria belum terpenuhi semua")
		}
	}
	if t.Risk != "low" && !t.Approved {
		return conflict(fmt.Sprintf("tiket risiko %s butuh approval sebelum masuk Done", t.Risk))
	}
	return nil
}

type Data struct {
	Workspaces []Workspace `json:"workspaces"`
	Tickets    []*Ticket   `json:"tickets"`
}

type Store struct {
	mu   sync.Mutex
	path string
	data Data
}

func openStore(path string) (*Store, error) {
	s := &Store{path: path}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(raw, &s.data); err != nil {
			return nil, fmt.Errorf("baca %s: %w", path, err)
		}
	}
	if len(s.data.Workspaces) == 0 {
		s.data.Workspaces = []Workspace{{ID: "personal", Name: "Personal"}}
	}
	if s.data.Tickets == nil {
		s.data.Tickets = []*Ticket{}
	}
	return s, s.save()
}

// save writes to a temp file first so a crash never leaves a half-written data file.
func (s *Store) save() error {
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) ticket(id string) (*Ticket, error) {
	for _, t := range s.data.Tickets {
		if t.ID == id {
			return t, nil
		}
	}
	return nil, apiError{http.StatusNotFound, "tiket tidak ditemukan"}
}

func (s *Store) session(id string) (*Ticket, int, error) {
	for _, t := range s.data.Tickets {
		for i, se := range t.Sessions {
			if se.ID == id {
				return t, i, nil
			}
		}
	}
	return nil, 0, apiError{http.StatusNotFound, "sesi tidak ditemukan"}
}

func (s *Store) hasWorkspace(id string) bool {
	for _, w := range s.data.Workspaces {
		if w.ID == id {
			return true
		}
	}
	return false
}

func (s *Store) nextOrder(workspace, status string) float64 {
	max := 0.0
	for _, t := range s.data.Tickets {
		if t.WorkspaceID == workspace && t.Status == status && t.Order > max {
			max = t.Order
		}
	}
	return max + 1
}

type apiError struct {
	code int
	msg  string
}

func (e apiError) Error() string { return e.msg }

func bad(msg string) error      { return apiError{http.StatusBadRequest, msg} }
func conflict(msg string) error { return apiError{http.StatusConflict, msg} }

func newID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func decode(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return bad("JSON tidak valid: " + err.Error())
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// handle runs fn under the store lock and persists the data after every write request.
// Handlers validate before they mutate, so a rejected request leaves the data untouched.
func (s *Store) handle(fn func(r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		out, err := fn(r)
		if err == nil && r.Method != http.MethodGet {
			if err = s.save(); err != nil {
				log.Printf("gagal menyimpan data: %v", err)
			}
		}
		if err != nil {
			code := http.StatusInternalServerError
			var ae apiError
			if errors.As(err, &ae) {
				code = ae.code
			}
			writeJSON(w, code, map[string]string{"error": err.Error()})
			return
		}
		if out == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

type ticketInput struct {
	WorkspaceID string      `json:"workspaceId"`
	Project     string      `json:"project"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Acceptance  []Criterion `json:"acceptance"`
	Risk        string      `json:"risk"`
	Approved    bool        `json:"approved"`
	Status      string      `json:"status"`
}

func (s *Store) normalize(in *ticketInput) error {
	in.Title = strings.TrimSpace(in.Title)
	in.Project = strings.TrimSpace(in.Project)
	if in.Title == "" {
		return bad("judul wajib diisi")
	}
	if in.Project == "" {
		in.Project = "unsorted"
	}
	if in.Risk == "" {
		in.Risk = "low"
	}
	if in.Status == "" {
		in.Status = "backlog"
	}
	if !validRisk[in.Risk] {
		return bad("risk harus low, medium, atau high")
	}
	if !validStatus[in.Status] {
		return bad("status tidak dikenal: " + in.Status)
	}
	if !s.hasWorkspace(in.WorkspaceID) {
		return bad("workspace tidak ditemukan")
	}
	criteria := []Criterion{}
	for _, c := range in.Acceptance {
		if c.Text = strings.TrimSpace(c.Text); c.Text != "" {
			criteria = append(criteria, c)
		}
	}
	in.Acceptance = criteria
	return nil
}

func (in ticketInput) apply(t *Ticket) {
	t.WorkspaceID = in.WorkspaceID
	t.Project = in.Project
	t.Title = in.Title
	t.Description = in.Description
	t.Acceptance = in.Acceptance
	t.Risk = in.Risk
	t.Approved = in.Approved
	t.Status = in.Status
}

func (s *Store) getState(r *http.Request) (any, error) {
	return s.data, nil
}

func (s *Store) createWorkspace(r *http.Request) (any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Name = strings.TrimSpace(in.Name); in.Name == "" {
		return nil, bad("nama workspace wajib diisi")
	}
	w := Workspace{ID: newID(), Name: in.Name}
	s.data.Workspaces = append(s.data.Workspaces, w)
	return w, nil
}

func (s *Store) createTicket(r *http.Request) (any, error) {
	var in ticketInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if err := s.normalize(&in); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	t := &Ticket{ID: newID(), Sessions: []*Session{}, CreatedAt: now, UpdatedAt: now}
	in.apply(t)
	if t.Status == "done" {
		if err := t.readyForDone(); err != nil {
			return nil, err
		}
	}
	t.Order = s.nextOrder(t.WorkspaceID, t.Status)
	s.data.Tickets = append(s.data.Tickets, t)
	return t, nil
}

func (s *Store) updateTicket(r *http.Request) (any, error) {
	t, err := s.ticket(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	var in ticketInput
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if err := s.normalize(&in); err != nil {
		return nil, err
	}
	next := *t
	in.apply(&next)
	if next.Status == "done" && t.Status != "done" {
		if err := next.readyForDone(); err != nil {
			return nil, err
		}
	}
	if next.Status != t.Status || next.WorkspaceID != t.WorkspaceID {
		next.Order = s.nextOrder(next.WorkspaceID, next.Status)
	}
	next.UpdatedAt = time.Now().UTC()
	*t = next
	return t, nil
}

func (s *Store) moveTicket(r *http.Request) (any, error) {
	t, err := s.ticket(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	var in struct {
		Status string   `json:"status"`
		Order  *float64 `json:"order"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if !validStatus[in.Status] {
		return nil, bad("status tidak dikenal: " + in.Status)
	}
	if in.Status == "done" && t.Status != "done" {
		if err := t.readyForDone(); err != nil {
			return nil, err
		}
	}
	order := s.nextOrder(t.WorkspaceID, in.Status)
	if in.Order != nil {
		order = *in.Order
	}
	t.Status, t.Order, t.UpdatedAt = in.Status, order, time.Now().UTC()
	return t, nil
}

func (s *Store) deleteTicket(r *http.Request) (any, error) {
	t, err := s.ticket(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	kept := s.data.Tickets[:0]
	for _, x := range s.data.Tickets {
		if x != t {
			kept = append(kept, x)
		}
	}
	s.data.Tickets = kept
	return nil, nil
}

func (s *Store) createSession(r *http.Request) (any, error) {
	t, err := s.ticket(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	var in struct {
		Agent    string `json:"agent"`
		ParentID string `json:"parentId"`
		Note     string `json:"note"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Agent = strings.TrimSpace(in.Agent); in.Agent == "" {
		return nil, bad("nama agent wajib diisi")
	}
	if in.ParentID != "" {
		found := false
		for _, se := range t.Sessions {
			found = found || se.ID == in.ParentID
		}
		if !found {
			return nil, bad("parent session tidak ada di tiket ini")
		}
	}
	now := time.Now().UTC()
	se := &Session{ID: newID(), Agent: in.Agent, ParentID: in.ParentID, Status: "running", Note: in.Note, StartedAt: now, UpdatedAt: now}
	t.Sessions = append(t.Sessions, se)
	if t.Status == "backlog" {
		t.Status = "in_progress"
		t.Order = s.nextOrder(t.WorkspaceID, t.Status)
	}
	t.UpdatedAt = now
	return se, nil
}

// patchSession doubles as the agent heartbeat: any call refreshes updatedAt,
// which the board uses to flag sessions that went quiet.
func (s *Store) patchSession(r *http.Request) (any, error) {
	t, i, err := s.session(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	var in struct {
		Status *string `json:"status"`
		Note   *string `json:"note"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if in.Status != nil && !validSession[*in.Status] {
		return nil, bad("status sesi harus running, stuck, done, atau failed")
	}
	se := t.Sessions[i]
	if in.Status != nil {
		se.Status = *in.Status
	}
	if in.Note != nil {
		se.Note = *in.Note
	}
	se.UpdatedAt = time.Now().UTC()
	return se, nil
}

func (s *Store) deleteSession(r *http.Request) (any, error) {
	t, i, err := s.session(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	gone := t.Sessions[i]
	t.Sessions = append(t.Sessions[:i], t.Sessions[i+1:]...)
	for _, se := range t.Sessions {
		if se.ParentID == gone.ID {
			se.ParentID = gone.ParentID
		}
	}
	return nil, nil
}

// version is set at build time: go build -ldflags "-X main.version=v1.2.3".
var version = "dev"

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "alamat server (default hanya bisa diakses dari komputer ini)")
	dataPath := flag.String("data", "data.json", "file penyimpanan data")
	showVersion := flag.Bool("version", false, "tampilkan versi lalu keluar")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	store, err := openStore(*dataPath)
	if err != nil {
		log.Fatal(err)
	}

	log.Printf("Kanban board %s jalan di http://%s", version, *addr)
	log.Fatal(http.ListenAndServe(*addr, newMux(store)))
}

func newMux(store *Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"version": version})
	})
	mux.HandleFunc("GET /api/state", store.handle(store.getState))
	mux.HandleFunc("POST /api/workspaces", store.handle(store.createWorkspace))
	mux.HandleFunc("POST /api/tickets", store.handle(store.createTicket))
	mux.HandleFunc("PUT /api/tickets/{id}", store.handle(store.updateTicket))
	mux.HandleFunc("DELETE /api/tickets/{id}", store.handle(store.deleteTicket))
	mux.HandleFunc("POST /api/tickets/{id}/move", store.handle(store.moveTicket))
	mux.HandleFunc("POST /api/tickets/{id}/sessions", store.handle(store.createSession))
	mux.HandleFunc("PATCH /api/sessions/{id}", store.handle(store.patchSession))
	mux.HandleFunc("DELETE /api/sessions/{id}", store.handle(store.deleteSession))
	mux.HandleFunc("POST /mcp", store.serveMCP)
	// No server-to-client SSE stream; the MCP spec asks for 405 on GET in that case.
	mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "gunakan POST", http.StatusMethodNotAllowed)
	})

	static, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err) // the web folder is embedded at compile time, so this cannot fail at runtime
	}
	mux.Handle("GET /", http.FileServerFS(static))
	return mux
}
