package main

// MCP endpoint (Model Context Protocol, Streamable HTTP transport).
// Every POST /mcp carries one JSON-RPC 2.0 message and gets one JSON reply;
// the server never opens an SSE stream, which the spec allows.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Newest first: the first entry is offered when the client asks for a version we do not know.
var mcpVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const mcpInstructions = `Kanban board untuk kerja agent. Alur yang diharapkan:
1. get_board untuk melihat tiket. Ambil tiket, lalu start_session (pakai parentId kalau kamu sub-agent).
2. Selama bekerja, panggil update_session minimal tiap beberapa menit: itu heartbeat. Sesi yang diam lebih dari 15 menit ditandai stuck di board.
3. Centang acceptance criteria dengan set_criterion, lalu move_ticket ke "testing" saat siap direview.
4. Done butuh semua kriteria terpenuhi; tiket risiko medium/high juga butuh approval manusia di board. Agent tidak bisa memberi approval atau menurunkan risiko, dan mengubah judul, spesifikasi, kriteria, atau risiko membatalkan approval yang sudah ada.`

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
)

func writeRPC(w http.ResponseWriter, id json.RawMessage, result any, rerr *rpcError) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	msg := map[string]any{"jsonrpc": "2.0", "id": id}
	if rerr != nil {
		msg["error"] = rerr
	} else {
		msg["result"] = result
	}
	writeJSON(w, http.StatusOK, msg)
}

// allowedOrigin blocks DNS rebinding: a page on another site must not be able
// to drive the board through a local server. Non-browser clients send no Origin.
func allowedOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	reqHost, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		reqHost = r.Host
	}
	return strings.EqualFold(host, reqHost)
}

func (s *Store) serveMCP(w http.ResponseWriter, r *http.Request) {
	if !allowedOrigin(r) {
		http.Error(w, "origin tidak diizinkan", http.StatusForbidden)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeRPC(w, nil, nil, &rpcError{rpcParseError, "body terlalu besar atau tidak terbaca"})
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeRPC(w, nil, nil, &rpcError{rpcParseError, "JSON tidak valid"})
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		writeRPC(w, req.ID, nil, &rpcError{rpcInvalidRequest, "bukan request JSON-RPC 2.0"})
		return
	}
	// Notifications (no id) need no reply.
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		ver := mcpVersions[0]
		for _, v := range mcpVersions {
			if v == p.ProtocolVersion {
				ver = v
			}
		}
		writeRPC(w, req.ID, map[string]any{
			"protocolVersion": ver,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "kanban-board", "title": "Kanban Board", "version": version},
			"instructions":    mcpInstructions,
		}, nil)
	case "ping":
		writeRPC(w, req.ID, map[string]any{}, nil)
	case "tools/list":
		list := make([]map[string]any, 0, len(mcpTools))
		for _, t := range mcpTools {
			list = append(list, map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"inputSchema": t.Schema,
				"annotations": map[string]any{"readOnlyHint": t.ReadOnly, "destructiveHint": false},
			})
		}
		writeRPC(w, req.ID, map[string]any{"tools": list}, nil)
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			writeRPC(w, req.ID, nil, &rpcError{rpcInvalidParams, "params tidak valid"})
			return
		}
		result, rerr := s.callTool(p.Name, p.Arguments)
		writeRPC(w, req.ID, result, rerr)
	default:
		writeRPC(w, req.ID, nil, &rpcError{rpcMethodNotFound, "method tidak dikenal: " + req.Method})
	}
}

type mcpTool struct {
	Name        string
	Description string
	Schema      map[string]any
	ReadOnly    bool
	// Target names the ticket a write tool acts on; callTool refuses it unless
	// a human allowed AI work on that ticket. Nil means not bound to a ticket.
	Target func(s *Store, args json.RawMessage) (*Ticket, error)
	Run    func(s *Store, args json.RawMessage) (any, error)
}

// targetByID reads the ticket id from the given argument.
func targetByID(field string) func(s *Store, args json.RawMessage) (*Ticket, error) {
	return func(s *Store, args json.RawMessage) (*Ticket, error) {
		var in map[string]json.RawMessage
		var id string
		if err := json.Unmarshal(args, &in); err != nil || json.Unmarshal(in[field], &id) != nil {
			return nil, bad("argumen tidak valid")
		}
		return s.ticket(id)
	}
}

func targetBySession(s *Store, args json.RawMessage) (*Ticket, error) {
	var in struct{ ID string }
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, bad("argumen tidak valid")
	}
	t, _, err := s.session(in.ID)
	return t, err
}

func obj(props map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func enum(desc string, values ...string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": values}
}

func strList(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

var ticketStatuses = []string{"backlog", "in_progress", "pending", "testing", "done"}

// No delete tools on purpose: removing tickets or sessions stays a human action on the board.
var mcpTools = []mcpTool{
	{
		Name:        "get_board",
		Description: "Lihat workspace dan tiket di board. Semua filter opsional. Hanya tiket dengan aiAllowed true yang boleh dikerjakan agent.",
		ReadOnly:    true,
		Schema: obj(map[string]any{
			"workspaceId": str("hanya tiket di workspace ini"),
			"project":     str("hanya tiket di project ini"),
			"status":      enum("hanya tiket dengan status ini", ticketStatuses...),
		}),
		Run: toolGetBoard,
	},
	{
		Name:        "get_ticket",
		Description: "Detail satu tiket: spesifikasi, acceptance criteria, risiko, approval, izin AI (aiAllowed), repo, dan sesi agent. Tiket dengan aiAllowed false hanya boleh dibaca.",
		ReadOnly:    true,
		Schema:      obj(map[string]any{"id": str("id tiket")}, "id"),
		Run: func(s *Store, args json.RawMessage) (any, error) {
			var in struct{ ID string }
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, bad("argumen tidak valid")
			}
			return s.ticket(in.ID)
		},
	},
	{
		Name:        "create_ticket",
		Description: "Buat tiket baru, selalu tanpa izin AI: manusia yang memberi izin lewat board. Tulis spesifikasi dan acceptance criteria yang jelas: itu rencana kerja untuk agent yang mengerjakannya.",
		Schema: obj(map[string]any{
			"title":       str("judul tiket"),
			"workspaceId": str("default: workspace pertama"),
			"project":     str("default: unsorted"),
			"description": str("spesifikasi atau rencana kerja (markdown)"),
			"acceptance":  strList("acceptance criteria"),
			"risk":        enum("default: low. Medium/high butuh approval manusia sebelum Done", "low", "medium", "high"),
			"status":      enum("default: backlog", ticketStatuses...),
		}, "title"),
		Run: toolCreateTicket,
	},
	{
		Name:        "update_ticket",
		Target:      targetByID("id"),
		Description: "Ubah judul, project, spesifikasi, atau tambah acceptance criteria. Risiko hanya bisa dinaikkan; approval hanya dari board, dan dibatalkan kalau judul, spesifikasi, kriteria, atau risiko berubah.",
		Schema: obj(map[string]any{
			"id":            str("id tiket"),
			"title":         str("judul baru"),
			"project":       str("project baru"),
			"description":   str("spesifikasi baru (menggantikan yang lama)"),
			"addAcceptance": strList("kriteria yang ditambahkan"),
			"risk":          enum("hanya boleh lebih tinggi dari sekarang", "low", "medium", "high"),
		}, "id"),
		Run: toolUpdateTicket,
	},
	{
		Name:        "set_criterion",
		Target:      targetByID("ticketId"),
		Description: "Tandai satu acceptance criterion terpenuhi atau belum.",
		Schema: obj(map[string]any{
			"ticketId": str("id tiket"),
			"index":    map[string]any{"type": "integer", "minimum": 0, "description": "posisi kriteria, mulai dari 0"},
			"done":     map[string]any{"type": "boolean"},
		}, "ticketId", "index", "done"),
		Run: toolSetCriterion,
	},
	{
		Name:        "move_ticket",
		Target:      targetByID("id"),
		Description: "Pindahkan tiket ke kolom lain. Done ditolak kalau review gate belum lolos.",
		Schema: obj(map[string]any{
			"id":     str("id tiket"),
			"status": enum("kolom tujuan", ticketStatuses...),
		}, "id", "status"),
		Run: func(s *Store, args json.RawMessage) (any, error) {
			var in struct{ ID, Status string }
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, bad("argumen tidak valid")
			}
			return s.invoke(s.moveTicket, in.ID, map[string]string{"status": in.Status})
		},
	},
	{
		Name:        "start_session",
		Target:      targetByID("ticketId"),
		Description: "Catat bahwa agent mulai mengerjakan tiket. Tiket di backlog otomatis pindah ke in_progress. Simpan id sesi yang dikembalikan.",
		Schema: obj(map[string]any{
			"ticketId": str("id tiket"),
			"agent":    str("nama agent, mis. claude"),
			"parentId": str("id sesi induk kalau kamu sub-agent"),
			"note":     str("apa yang sedang dikerjakan"),
		}, "ticketId", "agent"),
		Run: func(s *Store, args json.RawMessage) (any, error) {
			var in struct{ TicketID, Agent, ParentID, Note string }
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, bad("argumen tidak valid")
			}
			return s.invoke(s.createSession, in.TicketID, map[string]string{"agent": in.Agent, "parentId": in.ParentID, "note": in.Note})
		},
	},
	{
		Name:        "update_session",
		Target:      targetBySession,
		Description: "Heartbeat sesi: perbarui catatan atau status. Panggil rutin supaya sesi tidak ditandai stuck.",
		Schema: obj(map[string]any{
			"id":     str("id sesi"),
			"status": enum("status sesi", "running", "stuck", "done", "failed"),
			"note":   str("progres terbaru"),
		}, "id"),
		Run: func(s *Store, args json.RawMessage) (any, error) {
			var in struct {
				ID     string
				Status *string
				Note   *string
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, bad("argumen tidak valid")
			}
			return s.invoke(s.patchSession, in.ID, map[string]any{"status": in.Status, "note": in.Note})
		},
	},
}

// invoke runs a REST handler with a synthetic request, so MCP tools share the
// exact validation and review-gate rules of the HTTP API. The caller holds s.mu.
func (s *Store) invoke(fn func(*http.Request) (any, error), id string, body any) (any, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequest(http.MethodPost, "/", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	r.SetPathValue("id", id)
	return fn(r)
}

func (s *Store) callTool(name string, args json.RawMessage) (any, *rpcError) {
	var tool *mcpTool
	for i := range mcpTools {
		if mcpTools[i].Name == name {
			tool = &mcpTools[i]
		}
	}
	if tool == nil {
		return nil, &rpcError{rpcInvalidParams, "tool tidak dikenal: " + name}
	}
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	var out any
	var err error
	if tool.Target != nil {
		var t *Ticket
		if t, err = tool.Target(s, args); err == nil && !t.AIAllowed {
			err = apiError{http.StatusForbidden, "tiket ini tidak boleh dikerjakan AI"}
		}
	}
	if err == nil {
		out, err = tool.Run(s, args)
	}
	if err == nil && !tool.ReadOnly {
		err = s.save()
	}
	// Tool failures go back as results with isError, so the model can read and react to them.
	if err != nil {
		var ae apiError
		if !errors.As(err, &ae) {
			err = fmt.Errorf("kesalahan server: %w", err)
		}
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": err.Error()}},
			"isError": true,
		}, nil
	}
	text, _ := json.MarshalIndent(out, "", "  ")
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(text)}},
		"structuredContent": out,
	}, nil
}

func toolGetBoard(s *Store, args json.RawMessage) (any, error) {
	var in struct{ WorkspaceID, Project, Status string }
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, bad("argumen tidak valid")
	}
	tickets := []*Ticket{}
	for _, t := range s.data.Tickets {
		if (in.WorkspaceID == "" || t.WorkspaceID == in.WorkspaceID) &&
			(in.Project == "" || t.Project == in.Project) &&
			(in.Status == "" || t.Status == in.Status) {
			tickets = append(tickets, t)
		}
	}
	return Data{Workspaces: s.data.Workspaces, Tickets: tickets}, nil
}

func toolCreateTicket(s *Store, args json.RawMessage) (any, error) {
	var in struct {
		Title, WorkspaceID, Project, Description, Risk, Status string
		Acceptance                                             []string
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, bad("argumen tidak valid")
	}
	if in.WorkspaceID == "" {
		in.WorkspaceID = s.data.Workspaces[0].ID
	}
	criteria := make([]Criterion, 0, len(in.Acceptance))
	for _, c := range in.Acceptance {
		criteria = append(criteria, Criterion{Text: c})
	}
	return s.invoke(s.createTicket, "", ticketInput{
		WorkspaceID: in.WorkspaceID, Project: in.Project, Title: in.Title, Description: in.Description,
		Acceptance: criteria, Risk: in.Risk, Status: in.Status,
	})
}

var riskRank = map[string]int{"low": 0, "medium": 1, "high": 2}

// toolUpdateTicket is a partial update. It refuses to lower the risk and drops
// the human approval when what was approved changes, so an agent cannot talk its
// way past the review gate.
func toolUpdateTicket(s *Store, args json.RawMessage) (any, error) {
	var in struct {
		ID            string
		Title         *string
		Project       *string
		Description   *string
		Risk          *string
		AddAcceptance []string
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, bad("argumen tidak valid")
	}
	t, err := s.ticket(in.ID)
	if err != nil {
		return nil, err
	}
	next := ticketInput{
		WorkspaceID: t.WorkspaceID, Project: t.Project, Title: t.Title, Description: t.Description,
		Acceptance: append([]Criterion{}, t.Acceptance...), Risk: t.Risk, Approved: t.Approved, Status: t.Status,
		AIAllowed: t.AIAllowed, Repo: t.Repo,
	}
	if in.Title != nil {
		next.Title = *in.Title
	}
	if in.Project != nil {
		next.Project = *in.Project
	}
	if in.Description != nil {
		next.Description = *in.Description
	}
	if in.Risk != nil {
		rank, ok := riskRank[*in.Risk]
		if !ok {
			return nil, bad("risk harus low, medium, atau high")
		}
		if rank < riskRank[t.Risk] {
			return nil, bad("risiko hanya bisa diturunkan manusia lewat board")
		}
		next.Risk = *in.Risk
	}
	for _, c := range in.AddAcceptance {
		next.Acceptance = append(next.Acceptance, Criterion{Text: c})
	}
	if next.Title != t.Title || next.Description != t.Description || next.Risk != t.Risk || len(in.AddAcceptance) > 0 {
		next.Approved = false
	}
	return s.invoke(s.updateTicket, in.ID, next)
}

func toolSetCriterion(s *Store, args json.RawMessage) (any, error) {
	var in struct {
		TicketID string
		Index    int
		Done     bool
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, bad("argumen tidak valid")
	}
	t, err := s.ticket(in.TicketID)
	if err != nil {
		return nil, err
	}
	if in.Index < 0 || in.Index >= len(t.Acceptance) {
		return nil, bad(fmt.Sprintf("tiket ini punya %d kriteria; index di luar jangkauan", len(t.Acceptance)))
	}
	t.Acceptance[in.Index].Done = in.Done
	t.UpdatedAt = time.Now().UTC()
	return t, nil
}
