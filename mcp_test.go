package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type rpcReply struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type toolReply struct {
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
	IsError           bool            `json:"isError"`
	StructuredContent json.RawMessage `json:"structuredContent"`
}

func (s *testServer) rpc(method string, params any) rpcReply {
	s.t.Helper()
	var r rpcReply
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
	if code := s.do("POST", "/mcp", body, &r); code != http.StatusOK {
		s.t.Fatalf("%s: HTTP %d", method, code)
	}
	return r
}

// tool calls an MCP tool and decodes its structured result into out (if non-nil).
func (s *testServer) tool(name string, args map[string]any, out any) toolReply {
	s.t.Helper()
	r := s.rpc("tools/call", map[string]any{"name": name, "arguments": args})
	if r.Error != nil {
		s.t.Fatalf("%s: rpc error %s", name, r.Error.Message)
	}
	var tr toolReply
	if err := json.Unmarshal(r.Result, &tr); err != nil {
		s.t.Fatal(err)
	}
	if out != nil && !tr.IsError {
		if err := json.Unmarshal(tr.StructuredContent, out); err != nil {
			s.t.Fatal(err)
		}
	}
	return tr
}

func TestMCPHandshake(t *testing.T) {
	s := newTestServer(t)

	var init struct {
		ProtocolVersion string         `json:"protocolVersion"`
		Capabilities    map[string]any `json:"capabilities"`
	}
	r := s.rpc("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}})
	json.Unmarshal(r.Result, &init)
	if init.ProtocolVersion != "2025-06-18" || init.Capabilities["tools"] == nil {
		t.Fatalf("initialize = %s", r.Result)
	}
	r = s.rpc("initialize", map[string]any{"protocolVersion": "1999-01-01"})
	json.Unmarshal(r.Result, &init)
	if init.ProtocolVersion != mcpVersions[0] {
		t.Fatalf("unknown version should fall back to %s, got %s", mcpVersions[0], init.ProtocolVersion)
	}

	if code := s.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}, nil); code != http.StatusAccepted {
		t.Fatalf("notification: want 202, got %d", code)
	}

	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	json.Unmarshal(s.rpc("tools/list", nil).Result, &list)
	if len(list.Tools) != len(mcpTools) {
		t.Fatalf("tools/list returned %d tools", len(list.Tools))
	}
	for _, tool := range list.Tools {
		if tool.InputSchema["type"] != "object" {
			t.Errorf("%s: inputSchema type = %v", tool.Name, tool.InputSchema["type"])
		}
	}

	if r := s.rpc("nope", nil); r.Error == nil || r.Error.Code != rpcMethodNotFound {
		t.Fatalf("unknown method: %+v", r.Error)
	}
	if r := s.rpc("tools/call", map[string]any{"name": "nope"}); r.Error == nil || r.Error.Code != rpcInvalidParams {
		t.Fatalf("unknown tool: %+v", r.Error)
	}
	if code := s.do("GET", "/mcp", nil, nil); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp: want 405, got %d", code)
	}
}

func TestMCPOriginCheck(t *testing.T) {
	s := newTestServer(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for origin, want := range map[string]int{
		"":                      http.StatusOK,
		"http://localhost:5173": http.StatusOK,
		"http://example.com":    http.StatusForbidden,
		"http://evil.localhost": http.StatusForbidden,
	} {
		req := httptest.NewRequest("POST", "http://127.0.0.1:8080/mcp", strings.NewReader(body))
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		s.h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("Origin %q: want %d, got %d", origin, want, rec.Code)
		}
	}
}

// TestMCPAgentFlow walks the lifecycle an agent follows and checks the review gate holds over MCP.
func TestMCPAgentFlow(t *testing.T) {
	s := newTestServer(t)

	var tk Ticket
	s.tool("create_ticket", map[string]any{
		"title": "Tambah login", "project": "web", "risk": "medium",
		"acceptance": []string{"form login", "test lolos"},
	}, &tk)
	if tk.WorkspaceID != "personal" || tk.Status != "backlog" || len(tk.Acceptance) != 2 {
		t.Fatalf("create_ticket = %+v", tk)
	}
	// The human grants AI permission on the board before an agent may work on it.
	tk.AIAllowed = true
	if code := s.do("PUT", "/api/tickets/"+tk.ID, tk, nil); code != http.StatusOK {
		t.Fatalf("allow AI: %d", code)
	}

	var lead, sub Session
	s.tool("start_session", map[string]any{"ticketId": tk.ID, "agent": "claude"}, &lead)
	s.tool("start_session", map[string]any{"ticketId": tk.ID, "agent": "claude", "parentId": lead.ID}, &sub)
	if sub.ParentID != lead.ID {
		t.Fatalf("sub-agent parent = %q", sub.ParentID)
	}
	s.tool("update_session", map[string]any{"id": sub.ID, "status": "done", "note": "selesai"}, &sub)
	if sub.Status != "done" || sub.Note != "selesai" {
		t.Fatalf("update_session = %+v", sub)
	}

	if r := s.tool("move_ticket", map[string]any{"id": tk.ID, "status": "done"}, nil); !r.IsError {
		t.Fatal("done with open criteria should be refused")
	}
	for i := range 2 {
		s.tool("set_criterion", map[string]any{"ticketId": tk.ID, "index": i, "done": true}, nil)
	}
	if r := s.tool("set_criterion", map[string]any{"ticketId": tk.ID, "index": 5, "done": true}, nil); !r.IsError {
		t.Fatal("out-of-range criterion should be refused")
	}
	r := s.tool("move_ticket", map[string]any{"id": tk.ID, "status": "done"}, nil)
	if !r.IsError || !strings.Contains(r.Content[0].Text, "approval") {
		t.Fatalf("medium risk without approval should be refused, got %+v", r)
	}
	if r := s.tool("update_ticket", map[string]any{"id": tk.ID, "risk": "low"}, nil); !r.IsError {
		t.Fatal("agent must not lower the risk")
	}

	// Only the human approves, through the REST API the board uses.
	var current Ticket
	s.tool("get_ticket", map[string]any{"id": tk.ID}, &current)
	current.Approved = true
	if code := s.do("PUT", "/api/tickets/"+tk.ID, current, nil); code != http.StatusOK {
		t.Fatalf("approve: %d", code)
	}
	s.tool("update_ticket", map[string]any{"id": tk.ID, "description": "pakai OAuth", "addAcceptance": []string{"docs"}}, &tk)
	if tk.Description != "pakai OAuth" || len(tk.Acceptance) != 3 || len(tk.Sessions) != 2 {
		t.Fatalf("update_ticket lost fields: %+v", tk)
	}
	s.tool("set_criterion", map[string]any{"ticketId": tk.ID, "index": 2, "done": true}, nil)
	// The approval was for the old spec, so the human has to look again.
	if r := s.tool("move_ticket", map[string]any{"id": tk.ID, "status": "done"}, nil); !r.IsError {
		t.Fatal("done after the agent changed an approved spec should be refused")
	}
	s.tool("get_ticket", map[string]any{"id": tk.ID}, &current)
	current.Approved = true
	if code := s.do("PUT", "/api/tickets/"+tk.ID, current, nil); code != http.StatusOK {
		t.Fatalf("approve again: %d", code)
	}
	s.tool("move_ticket", map[string]any{"id": tk.ID, "status": "done"}, &tk)
	if tk.Status != "done" {
		t.Fatalf("status = %s", tk.Status)
	}

	var board Data
	s.tool("get_board", map[string]any{"status": "done"}, &board)
	if len(board.Tickets) != 1 {
		t.Fatalf("get_board filter returned %d tickets", len(board.Tickets))
	}

	// Writes made over MCP must reach the data file.
	reopened := openTestStore(t, s.path)
	if got, _ := reopened.ticket(tk.ID); got == nil || got.Status != "done" {
		t.Fatal("MCP changes were not persisted")
	}
}

func TestMCPSpecChangeCancelsApproval(t *testing.T) {
	s := newTestServer(t)
	for _, c := range []struct {
		name string
		args map[string]any
		want bool
	}{
		{"spec", map[string]any{"description": "spec baru"}, false},
		{"judul", map[string]any{"title": "Judul baru"}, false},
		{"kriteria", map[string]any{"addAcceptance": []string{"b"}}, false},
		{"risiko", map[string]any{"risk": "high"}, false},
		{"isi yang sama", map[string]any{"title": "Tiket", "description": "spec", "risk": "medium"}, true},
		{"project", map[string]any{"project": "web"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			tk := s.createTicket(map[string]any{
				"description": "spec", "risk": "medium", "approved": true, "aiAllowed": true, "repo": "a/b",
				"acceptance": []map[string]any{{"text": "a"}},
			})
			// Ticking a criterion is progress on the approved spec, not a change to it.
			s.tool("set_criterion", map[string]any{"ticketId": tk.ID, "index": 0, "done": true}, &tk)
			if !tk.Approved {
				t.Fatal("set_criterion membatalkan approval")
			}
			c.args["id"] = tk.ID
			s.tool("update_ticket", c.args, &tk)
			if tk.Approved != c.want {
				t.Errorf("approved = %v, mau %v", tk.Approved, c.want)
			}
			if !tk.AIAllowed || tk.Repo != "a/b" {
				t.Errorf("izin AI atau repo hilang: %+v", tk)
			}
		})
	}
}

const refusedAI = "tiket ini tidak boleh dikerjakan AI"

func TestMCPRefusesTicketsWithoutAI(t *testing.T) {
	s := newTestServer(t)
	off := s.createTicket(map[string]any{"acceptance": []map[string]any{{"text": "a"}}})
	var se Session
	s.do("POST", "/api/tickets/"+off.ID+"/sessions", map[string]any{"agent": "manusia"}, &se)

	for _, c := range []struct {
		name string
		args map[string]any
	}{
		{"update_ticket", map[string]any{"id": off.ID, "title": "x"}},
		{"set_criterion", map[string]any{"ticketId": off.ID, "index": 0, "done": true}},
		{"move_ticket", map[string]any{"id": off.ID, "status": "testing"}},
		{"start_session", map[string]any{"ticketId": off.ID, "agent": "claude"}},
		{"update_session", map[string]any{"id": se.ID, "note": "heartbeat"}},
	} {
		r := s.tool(c.name, c.args, nil)
		if !r.IsError || r.Content[0].Text != refusedAI {
			t.Errorf("%s: %+v", c.name, r)
		}
	}

	var got Ticket
	reopened := openTestStore(t, s.path)
	if tk, _ := reopened.ticket(off.ID); tk.Title != "Tiket" || tk.Status != "in_progress" || len(tk.Sessions) != 1 || tk.Acceptance[0].Done {
		t.Fatalf("tiket berubah: %+v", tk)
	}
	if r := s.tool("get_ticket", map[string]any{"id": off.ID}, &got); r.IsError || got.ID != off.ID {
		t.Fatalf("get_ticket harus tetap bisa membaca: %+v", r)
	}
	if !strings.Contains(r0(s.tool("get_ticket", map[string]any{"id": off.ID}, nil)), `"aiAllowed": false`) {
		t.Fatal("get_ticket harus menyertakan aiAllowed")
	}
}

func r0(r toolReply) string { return r.Content[0].Text }

func TestMCPCannotGrantAI(t *testing.T) {
	s := newTestServer(t)
	var made Ticket
	s.tool("create_ticket", map[string]any{"title": "Buatan agent", "aiAllowed": true, "repo": "a/b"}, &made)
	if made.ID == "" || made.AIAllowed {
		t.Fatalf("create_ticket via MCP harus tanpa izin AI: %+v", made)
	}

	on := s.createTicket(map[string]any{"aiAllowed": true, "repo": "Rzq12/test123"})
	var upd Ticket
	if r := s.tool("update_ticket", map[string]any{"id": on.ID, "title": "Judul baru"}, &upd); r.IsError {
		t.Fatalf("update_ticket: %s", r0(r))
	}
	if upd.Title != "Judul baru" || !upd.AIAllowed || upd.Repo != "Rzq12/test123" {
		t.Fatalf("update_ticket mengubah izin atau repo: %+v", upd)
	}
}
