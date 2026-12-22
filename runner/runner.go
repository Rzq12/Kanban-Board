package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"time"
)

// Job is one ticket handed to a sandbox.
type Job struct {
	TicketID, Title, Repo, Branch string
	// PR is the open pull request this job revises, and Feedback its review;
	// both are empty for new work.
	PR, Feedback string
}

// Result is how a sandbox run ended. Out is a host directory with what the
// sandbox left in /work/out; HasBundle says it holds commits to publish.
type Result struct {
	ExitCode  int
	Err       error
	TimedOut  bool
	Out       string
	HasBundle bool
}

// Publisher is the runner's side of GitHub. It runs on the host with the write
// token, which never enters a sandbox.
type Publisher interface {
	// Prepare picks the branch to work on, continuing an open pull request.
	Prepare(ctx context.Context, j Job) (Job, error)
	// Publish pushes the sandbox's commits and opens the pull request, or
	// updates the one the job revises.
	Publish(ctx context.Context, j Job, outDir string) (prURL string, err error)
}

// Sandbox runs one job in isolation. Start returns at once; the channel gets
// exactly one Result when the run is over.
type Sandbox interface {
	Start(ctx context.Context, j Job) <-chan Result
	Kill(ticketID string)
}

type running struct {
	job     Job
	done    <-chan Result
	revoked bool
}

// Runner works one AI-allowed ticket at a time. Every ticket it takes ends in
// testing or pending, so a failed ticket is not retried until a human moves it
// back to the backlog.
type Runner struct {
	Board     Board
	Sandbox   Sandbox
	Publisher Publisher
	Timeout   time.Duration
	Log       *log.Logger

	current *running
	orphans []string
}

// Recover hands over tickets whose sandboxes were left behind by a runner that
// died; they are parked once the board can be read.
func (r *Runner) Recover(ticketIDs []string) { r.orphans = append(r.orphans, ticketIDs...) }

// Tick looks at the board once: it stops work whose permission was revoked,
// cleans up after a finished run, or starts the next ticket.
func (r *Runner) Tick(ctx context.Context) {
	tickets, err := r.Board.Tickets(ctx)
	if err != nil {
		r.Log.Printf("baca board gagal: %v", err)
		return
	}
	byID := map[string]*Ticket{}
	for i := range tickets {
		byID[tickets[i].ID] = &tickets[i]
	}
	if len(r.orphans) > 0 {
		for _, id := range r.orphans {
			if t := byID[id]; t != nil {
				r.Log.Printf("tiket %s: sisa runner sebelumnya, dipindah ke pending", id)
				r.park(ctx, t, "dihentikan: runner sempat mati")
			}
		}
		r.orphans = nil
		return // the ticket list predates the parking
	}

	if c := r.current; c != nil {
		t := byID[c.job.TicketID]
		if (t == nil || !t.AIAllowed) && !c.revoked {
			r.Log.Printf("tiket %s: izin AI dicabut, sandbox dihentikan", c.job.TicketID)
			r.Sandbox.Kill(c.job.TicketID)
			c.revoked = true
		}
		select {
		case res := <-c.done:
			r.current = nil
			r.cleanup(ctx, c, t, res)
		default:
		}
		// The ticket list predates the cleanup, so pick the next job on the next tick.
		return
	}

	if next := pick(tickets); next != nil {
		j := Job{TicketID: next.ID, Title: next.Title, Repo: next.Repo, Branch: "ai/" + next.ID}
		if s := slug(next.Title); s != "" {
			j.Branch += "-" + s
		}
		pctx, cancel := context.WithTimeout(ctx, time.Minute)
		j, err := r.Publisher.Prepare(pctx, j)
		cancel()
		if err != nil {
			r.Log.Printf("tiket %s: siapkan branch gagal: %v", next.ID, err)
			r.report(ctx, next.ID, "gagal menyiapkan branch: "+err.Error())
			r.move(ctx, next.ID, "pending")
			return
		}
		r.Log.Printf("tiket %s: mulai (%q, repo %q, branch %q, revisi %q)", j.TicketID, j.Title, j.Repo, j.Branch, j.PR)
		r.current = &running{job: j, done: r.Sandbox.Start(ctx, j)}
	}
}

// Shutdown stops the running sandbox, if any, and parks its ticket in pending.
func (r *Runner) Shutdown(ctx context.Context) {
	c := r.current
	if c == nil {
		return
	}
	r.current = nil
	r.Sandbox.Kill(c.job.TicketID)
	select {
	case res := <-c.done:
		if res.Out != "" {
			os.RemoveAll(res.Out)
		}
	case <-ctx.Done():
	}
	tickets, err := r.Board.Tickets(ctx)
	if err != nil {
		r.Log.Printf("tiket %s: baca board saat berhenti gagal: %v", c.job.TicketID, err)
		return
	}
	for i := range tickets {
		if tickets[i].ID == c.job.TicketID {
			r.park(ctx, &tickets[i], "dihentikan: runner berhenti")
		}
	}
}

func (r *Runner) cleanup(ctx context.Context, c *running, t *Ticket, res Result) {
	r.Log.Printf("tiket %s: sandbox selesai (kode %d, timeout %v, err %v, bundle %v)", c.job.TicketID, res.ExitCode, res.TimedOut, res.Err, res.HasBundle)
	if res.Out != "" {
		defer os.RemoveAll(res.Out)
	}
	if t == nil {
		return // deleted on the board while it ran
	}
	if c.revoked {
		r.park(ctx, t, "dihentikan: izin AI dicabut")
		return
	}
	clean := res.ExitCode == 0 && !res.TimedOut && res.Err == nil
	if !clean || !res.HasBundle {
		r.park(ctx, t, r.note(res))
		return
	}

	r.failRunning(ctx, t, "sandbox selesai tanpa menutup sesi")
	url, err := r.Publisher.Publish(ctx, c.job, res.Out)
	if err != nil {
		r.Log.Printf("tiket %s: terbitkan PR gagal: %v", t.ID, err)
		r.report(ctx, t.ID, "gagal menerbitkan PR: "+err.Error())
		if t.Status != "pending" {
			r.move(ctx, t.ID, "pending")
		}
		return
	}
	what := "PR dibuka"
	if c.job.PR != "" {
		what = "PR diperbarui"
	}
	r.Log.Printf("tiket %s: %s %s", t.ID, what, url)
	r.report(ctx, t.ID, what+": "+url)
	if t.Status != "testing" {
		r.move(ctx, t.ID, "testing")
	}
}

func (r *Runner) report(ctx context.Context, ticketID, note string) {
	if err := r.Board.Report(ctx, ticketID, note); err != nil {
		r.Log.Printf("tiket %s: catat di board gagal: %v", ticketID, err)
	}
}

func (r *Runner) move(ctx context.Context, ticketID, status string) {
	if err := r.Board.Move(ctx, ticketID, status); err != nil {
		r.Log.Printf("tiket %s: pindah ke %s gagal: %v", ticketID, status, err)
	}
}

func (r *Runner) failRunning(ctx context.Context, t *Ticket, note string) {
	for _, se := range t.Sessions {
		if se.Status == "running" {
			if err := r.Board.FailSession(ctx, se.ID, note); err != nil {
				r.Log.Printf("tiket %s: tutup sesi %s gagal: %v", t.ID, se.ID, err)
			}
		}
	}
}

func (r *Runner) note(res Result) string {
	switch {
	case res.TimedOut:
		return fmt.Sprintf("timeout setelah %s", r.Timeout)
	case res.Err != nil:
		return "sandbox gagal: " + res.Err.Error()
	case res.ExitCode != 0:
		return fmt.Sprintf("sandbox keluar dengan kode %d", res.ExitCode)
	}
	return "sandbox selesai tanpa menutup sesi"
}

// park fails the ticket's open sessions with note and moves a ticket that is
// still in backlog or in_progress to pending, for a human to look at.
func (r *Runner) park(ctx context.Context, t *Ticket, note string) {
	r.failRunning(ctx, t, note)
	if t.Status == "backlog" || t.Status == "in_progress" {
		r.move(ctx, t.ID, "pending")
	}
}

// pick returns the first AI-allowed backlog ticket in board order.
func pick(tickets []Ticket) *Ticket {
	var c []*Ticket
	for i := range tickets {
		if t := &tickets[i]; t.AIAllowed && t.Status == "backlog" {
			c = append(c, t)
		}
	}
	if len(c) == 0 {
		return nil
	}
	sort.SliceStable(c, func(i, j int) bool {
		if c[i].Order != c[j].Order {
			return c[i].Order < c[j].Order
		}
		return c[i].CreatedAt.Before(c[j].CreatedAt)
	})
	return c[0]
}

// slug turns a title into a branch-safe fragment of at most 40 characters.
func slug(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	s := b.String()
	if len(s) > 40 {
		s = s[:40]
	}
	return strings.TrimRight(s, "-")
}
