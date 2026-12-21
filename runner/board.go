package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Ticket and Session mirror the fields of the board's JSON that the runner reads.
type Ticket struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	Repo      string    `json:"repo"`
	AIAllowed bool      `json:"aiAllowed"`
	Order     float64   `json:"order"`
	CreatedAt time.Time `json:"createdAt"`
	Sessions  []Session `json:"sessions"`
}

type Session struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// Board is what the runner needs from the kanban board.
type Board interface {
	Tickets(ctx context.Context) ([]Ticket, error)
	FailSession(ctx context.Context, id, note string) error
	Move(ctx context.Context, ticketID, status string) error
	// Report records a note from the runner itself as a finished session.
	Report(ctx context.Context, ticketID, note string) error
}

// httpBoard talks to the board's REST API behind basic auth. The runner is the
// trusted host component, so it uses REST rather than the agent-facing MCP.
type httpBoard struct {
	Base, User, Pass string
	Client           *http.Client
}

func (b *httpBoard) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.Base+path, rd)
	if err != nil {
		return err
	}
	req.SetBasicAuth(b.User, b.Pass)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s %s: HTTP %d %s", method, path, resp.StatusCode, bytes.TrimSpace(msg))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (b *httpBoard) Tickets(ctx context.Context) ([]Ticket, error) {
	var state struct {
		Tickets []Ticket `json:"tickets"`
	}
	if err := b.do(ctx, http.MethodGet, "/api/state", nil, &state); err != nil {
		return nil, err
	}
	return state.Tickets, nil
}

func (b *httpBoard) FailSession(ctx context.Context, id, note string) error {
	return b.do(ctx, http.MethodPatch, "/api/sessions/"+url.PathEscape(id), map[string]string{"status": "failed", "note": note}, nil)
}

func (b *httpBoard) Move(ctx context.Context, ticketID, status string) error {
	return b.do(ctx, http.MethodPost, "/api/tickets/"+url.PathEscape(ticketID)+"/move", map[string]string{"status": status}, nil)
}

func (b *httpBoard) Report(ctx context.Context, ticketID, note string) error {
	var se Session
	if err := b.do(ctx, http.MethodPost, "/api/tickets/"+url.PathEscape(ticketID)+"/sessions",
		map[string]string{"agent": "kanban-runner", "note": note}, &se); err != nil {
		return err
	}
	return b.do(ctx, http.MethodPatch, "/api/sessions/"+url.PathEscape(se.ID), map[string]string{"status": "done"}, nil)
}
