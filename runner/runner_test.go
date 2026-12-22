package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type call struct{ kind, id, arg string }

type fakeBoard struct {
	tickets []Ticket
	err     error
	calls   []call
}

func (b *fakeBoard) Tickets(context.Context) ([]Ticket, error) { return b.tickets, b.err }
func (b *fakeBoard) FailSession(_ context.Context, id, note string) error {
	b.calls = append(b.calls, call{"fail", id, note})
	return nil
}
func (b *fakeBoard) Move(_ context.Context, id, status string) error {
	b.calls = append(b.calls, call{"move", id, status})
	return nil
}
func (b *fakeBoard) Report(_ context.Context, id, note string) error {
	b.calls = append(b.calls, call{"report", id, note})
	return nil
}

type fakePublisher struct {
	jobs    []Job
	url     string
	err     error
	prepare func(Job) (Job, error)
}

func (p *fakePublisher) Prepare(_ context.Context, j Job) (Job, error) {
	if p.prepare == nil {
		return j, nil
	}
	return p.prepare(j)
}

func (p *fakePublisher) Publish(_ context.Context, j Job, outDir string) (string, error) {
	p.jobs = append(p.jobs, j)
	return p.url, p.err
}

type fakeSandbox struct {
	started []Job
	killed  []string
	done    chan Result
}

func (s *fakeSandbox) Start(_ context.Context, j Job) <-chan Result {
	s.started = append(s.started, j)
	s.done = make(chan Result, 1)
	return s.done
}
func (s *fakeSandbox) Kill(id string) { s.killed = append(s.killed, id) }

func newRunner(b *fakeBoard, s *fakeSandbox) *Runner {
	return &Runner{Board: b, Sandbox: s, Publisher: &fakePublisher{url: "https://github.com/x/y/pull/1"},
		Timeout: 60 * time.Minute, Log: log.New(io.Discard, "", 0)}
}

var t0 = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)

func TestPicksOldestAllowedBacklog(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{
		{ID: "off", Title: "Tanpa izin", Status: "backlog", Order: 0, CreatedAt: t0},
		{ID: "prog", Title: "Sudah jalan", Status: "in_progress", AIAllowed: true, Order: 0, CreatedAt: t0},
		{ID: "late", Title: "Belakangan", Status: "backlog", AIAllowed: true, Order: 2, CreatedAt: t0},
		{ID: "b", Title: "Kedua sama", Status: "backlog", AIAllowed: true, Order: 1, CreatedAt: t0.Add(time.Hour)},
		{ID: "a", Title: "Tambah Login", Status: "backlog", AIAllowed: true, Order: 1, CreatedAt: t0, Repo: "Rzq12/test123"},
	}}
	s := &fakeSandbox{}
	newRunner(b, s).Tick(context.Background())
	if len(s.started) != 1 {
		t.Fatalf("started %d jobs", len(s.started))
	}
	want := Job{TicketID: "a", Title: "Tambah Login", Repo: "Rzq12/test123", Branch: "ai/a-tambah-login"}
	if s.started[0] != want {
		t.Fatalf("job = %+v, mau %+v", s.started[0], want)
	}
}

func TestNoAllowedTicketStartsNothing(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{{ID: "off", Title: "x", Status: "backlog"}}}
	s := &fakeSandbox{}
	newRunner(b, s).Tick(context.Background())
	if len(s.started) != 0 {
		t.Fatal("tiket tanpa izin AI tidak boleh diambil")
	}
}

func TestOneJobAtATime(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{
		{ID: "a", Title: "a", Status: "backlog", AIAllowed: true},
		{ID: "b", Title: "b", Status: "backlog", AIAllowed: true, Order: 1},
	}}
	s := &fakeSandbox{}
	r := newRunner(b, s)
	r.Tick(context.Background())
	r.Tick(context.Background())
	if len(s.started) != 1 {
		t.Fatalf("started %d jobs while one is running", len(s.started))
	}
}

func TestRevokeKillsAndParksTicket(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{{ID: "a", Title: "a", Status: "backlog", AIAllowed: true}}}
	s := &fakeSandbox{}
	r := newRunner(b, s)
	r.Tick(context.Background())

	b.tickets = []Ticket{{ID: "a", Title: "a", Status: "in_progress", AIAllowed: false,
		Sessions: []Session{{ID: "s1", Status: "running"}, {ID: "s0", Status: "done"}}}}
	r.Tick(context.Background())
	if len(s.killed) != 1 || s.killed[0] != "a" {
		t.Fatalf("killed = %v", s.killed)
	}
	r.Tick(context.Background()) // container still shutting down: no second kill
	if len(s.killed) != 1 {
		t.Fatalf("killed twice: %v", s.killed)
	}

	s.done <- Result{ExitCode: 137}
	r.Tick(context.Background())
	want := []call{{"fail", "s1", "dihentikan: izin AI dicabut"}, {"move", "a", "pending"}}
	if !equalCalls(b.calls, want) {
		t.Fatalf("calls = %v, mau %v", b.calls, want)
	}
	if len(s.started) != 1 {
		t.Fatal("tiket yang dicabut tidak boleh diambil lagi")
	}
}

func TestCleanupAfterExit(t *testing.T) {
	cases := []struct {
		name   string
		res    Result
		status string
		want   []call
	}{
		{"gagal, masih in_progress", Result{ExitCode: 1}, "in_progress",
			[]call{{"fail", "s1", "sandbox keluar dengan kode 1"}, {"move", "a", "pending"}}},
		{"timeout", Result{TimedOut: true, ExitCode: -1}, "in_progress",
			[]call{{"fail", "s1", "timeout setelah 1h0m0s"}, {"move", "a", "pending"}}},
		{"error saat start", Result{Err: errors.New("docker tidak ada"), ExitCode: -1}, "backlog",
			[]call{{"fail", "s1", "sandbox gagal: docker tidak ada"}, {"move", "a", "pending"}}},
		{"selesai tapi lupa menutup sesi", Result{}, "in_progress",
			[]call{{"fail", "s1", "sandbox selesai tanpa menutup sesi"}, {"move", "a", "pending"}}},
		{"sudah di testing", Result{}, "testing",
			[]call{{"fail", "s1", "sandbox selesai tanpa menutup sesi"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := &fakeBoard{tickets: []Ticket{{ID: "a", Title: "a", Status: "backlog", AIAllowed: true}}}
			s := &fakeSandbox{}
			r := newRunner(b, s)
			r.Tick(context.Background())
			b.tickets = []Ticket{{ID: "a", Title: "a", Status: c.status, AIAllowed: true,
				Sessions: []Session{{ID: "s1", Status: "running"}}}}
			s.done <- c.res
			r.Tick(context.Background())
			if !equalCalls(b.calls, c.want) {
				t.Fatalf("calls = %v, mau %v", b.calls, c.want)
			}
		})
	}
}

func TestCleanTicketNeedsNoCalls(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{{ID: "a", Title: "a", Status: "backlog", AIAllowed: true}}}
	s := &fakeSandbox{}
	r := newRunner(b, s)
	r.Tick(context.Background())
	b.tickets = []Ticket{{ID: "a", Title: "a", Status: "testing", AIAllowed: true, Sessions: []Session{{ID: "s1", Status: "done"}}}}
	s.done <- Result{}
	r.Tick(context.Background())
	if len(b.calls) != 0 {
		t.Fatalf("calls = %v", b.calls)
	}
	b.tickets = append(b.tickets, Ticket{ID: "n", Title: "n", Status: "backlog", AIAllowed: true})
	r.Tick(context.Background())
	if len(s.started) != 2 || s.started[1].TicketID != "n" {
		t.Fatalf("tiket berikutnya tidak diambil: %+v", s.started)
	}
}

func TestBoardErrorKeepsJob(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{{ID: "a", Title: "a", Status: "backlog", AIAllowed: true}}}
	s := &fakeSandbox{}
	r := newRunner(b, s)
	r.Tick(context.Background())
	b.err = errors.New("HTTP 401")
	r.Tick(context.Background())
	if len(s.killed) != 0 || len(s.started) != 1 {
		t.Fatalf("killed %v started %d", s.killed, len(s.started))
	}
	b.err = nil
	b.tickets[0].AIAllowed = false
	r.Tick(context.Background())
	if len(s.killed) != 1 {
		t.Fatal("runner harus pulih setelah board bisa dijangkau lagi")
	}
}

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"Tambah Fitur: Login & OAuth!": "tambah-fitur-login-oauth",
		"  ---  ":                      "",
		"Perbaiki bug di halaman pembayaran yang sangat panjang sekali": "perbaiki-bug-di-halaman-pembayaran-yang",
	}
	for in, want := range cases {
		got := slug(in)
		if got != want || len(got) > 40 || strings.HasSuffix(got, "-") {
			t.Errorf("slug(%q) = %q, mau %q", in, got, want)
		}
	}
}

func TestBranchWithoutSlug(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{{ID: "a", Title: "!!!", Status: "backlog", AIAllowed: true}}}
	s := &fakeSandbox{}
	newRunner(b, s).Tick(context.Background())
	if s.started[0].Branch != "ai/a" {
		t.Fatalf("branch = %q", s.started[0].Branch)
	}
}

func TestRevisionRunsOnPreparedBranch(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{{ID: "a", Title: "Judul baru", Status: "backlog", AIAllowed: true, Repo: "x/y"}}}
	s := &fakeSandbox{}
	r := newRunner(b, s)
	pr := "https://github.com/x/y/pull/1"
	pub := &fakePublisher{url: pr, prepare: func(j Job) (Job, error) {
		j.Branch, j.PR, j.Feedback = "ai/a-judul-lama", pr, "perbaiki"
		return j, nil
	}}
	r.Publisher = pub
	r.Tick(t.Context())
	if len(s.started) != 1 || s.started[0].Branch != "ai/a-judul-lama" || s.started[0].Feedback != "perbaiki" {
		t.Fatalf("job = %+v", s.started)
	}

	b.tickets[0].Status = "testing"
	s.done <- Result{HasBundle: true}
	r.Tick(t.Context())
	if len(pub.jobs) != 1 || pub.jobs[0].Branch != "ai/a-judul-lama" {
		t.Fatalf("yang diterbitkan: %+v", pub.jobs)
	}
	if want := []call{{"report", "a", "PR diperbarui: " + pr}}; !equalCalls(b.calls, want) {
		t.Fatalf("calls = %v, mau %v", b.calls, want)
	}
}

func TestPrepareFailureParksTicket(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{{ID: "a", Title: "a", Status: "backlog", AIAllowed: true, Repo: "x/y"}}}
	s := &fakeSandbox{}
	r := newRunner(b, s)
	r.Publisher = &fakePublisher{prepare: func(j Job) (Job, error) { return j, errors.New("repo tidak ditemukan") }}
	r.Tick(t.Context())
	want := []call{{"report", "a", "gagal menyiapkan branch: repo tidak ditemukan"}, {"move", "a", "pending"}}
	if len(s.started) != 0 || !equalCalls(b.calls, want) {
		t.Fatalf("started %v calls %v", s.started, b.calls)
	}
}

func TestHTTPBoard(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "riezqidr" || p != "rahasia" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
		if r.URL.Path == "/api/state" {
			io.WriteString(w, `{"workspaces":[],"tickets":[{"id":"a","title":"t","status":"backlog","aiAllowed":true,"repo":"x/y","order":1,"createdAt":"2026-12-21T00:00:00Z","sessions":[{"id":"s1","status":"running"}]}]}`)
			return
		}
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	b := &httpBoard{Base: srv.URL, User: "riezqidr", Pass: "rahasia", Client: srv.Client()}
	ts, err := b.Tickets(context.Background())
	if err != nil || len(ts) != 1 || !ts[0].AIAllowed || ts[0].Repo != "x/y" || ts[0].Sessions[0].ID != "s1" || !ts[0].CreatedAt.Equal(t0) {
		t.Fatalf("tickets = %+v, err %v", ts, err)
	}
	if err := b.FailSession(context.Background(), "s1", "catatan"); err != nil {
		t.Fatal(err)
	}
	if err := b.Move(context.Background(), "a", "pending"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /api/state ",
		`PATCH /api/sessions/s1 {"note":"catatan","status":"failed"}`,
		`POST /api/tickets/a/move {"status":"pending"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nmau:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	bad := &httpBoard{Base: srv.URL, User: "riezqidr", Pass: "salah", Client: srv.Client()}
	if _, err := bad.Tickets(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("401 harus jadi error, dapat %v", err)
	}
}

func equalCalls(a, b []call) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRecoverParksOrphans(t *testing.T) {
	b := &fakeBoard{err: errors.New("board belum siap")}
	s := &fakeSandbox{}
	r := newRunner(b, s)
	r.Recover([]string{"a", "gone"})
	r.Tick(context.Background()) // board unreachable: keep the orphans for later
	if len(b.calls) != 0 {
		t.Fatalf("calls = %v", b.calls)
	}
	b.err = nil
	b.tickets = []Ticket{
		{ID: "a", Title: "a", Status: "in_progress", AIAllowed: true, Sessions: []Session{{ID: "s1", Status: "running"}}},
		{ID: "n", Title: "n", Status: "backlog", AIAllowed: true},
	}
	r.Tick(context.Background())
	want := []call{{"fail", "s1", "dihentikan: runner sempat mati"}, {"move", "a", "pending"}}
	if !equalCalls(b.calls, want) {
		t.Fatalf("calls = %v, mau %v", b.calls, want)
	}
	r.Tick(context.Background())
	if len(b.calls) != 2 {
		t.Fatalf("orphans parked twice: %v", b.calls)
	}
}

func TestRedactSecrets(t *testing.T) {
	t.Setenv("BOARD_PASS", "p4ssw0rd-board")
	in := "token ghp_abcDEF123 dan github_pat_11AA_bbCC serta sk-ant-oat01-xyz_9 lalu p4ssw0rd-board selesai"
	got := redact(in)
	for _, s := range []string{"ghp_abcDEF123", "github_pat_11AA_bbCC", "sk-ant-oat01-xyz_9", "p4ssw0rd-board"} {
		if strings.Contains(got, s) {
			t.Fatalf("rahasia %q masih ada: %s", s, got)
		}
	}
	if !strings.Contains(got, "selesai") || !strings.Contains(got, "[disensor]") {
		t.Fatalf("teks lain hilang: %s", got)
	}
}

func TestDockerNetwork(t *testing.T) {
	d := dockerSandbox{Image: "img", Network: "kanban-sandbox"}
	if !strings.Contains(strings.Join(d.args(Job{TicketID: "a"}), " "), "--network kanban-sandbox") {
		t.Fatal("sandbox harus memakai network khusus")
	}
	if strings.Contains(strings.Join(dockerSandbox{Image: "img"}.args(Job{TicketID: "a"}), " "), "--network") {
		t.Fatal("tanpa Network, docker memakai default")
	}
}

// finish runs one ticket through the runner and ends it with res, with the
// ticket in the given state when the sandbox exits.
func finish(t *testing.T, after Ticket, res Result, pub *fakePublisher) *fakeBoard {
	t.Helper()
	b := &fakeBoard{tickets: []Ticket{{ID: after.ID, Title: after.Title, Status: "backlog", AIAllowed: true, Repo: "Rzq12/test123"}}}
	s := &fakeSandbox{}
	r := newRunner(b, s)
	r.Publisher = pub
	r.Tick(context.Background())
	b.tickets = []Ticket{after}
	s.done <- res
	r.Tick(context.Background())
	return b
}

func TestPublishesPRAfterCleanRun(t *testing.T) {
	pub := &fakePublisher{url: "https://github.com/Rzq12/test123/pull/7"}
	b := finish(t, Ticket{ID: "a", Title: "a", Status: "testing", AIAllowed: true, Sessions: []Session{{ID: "s1", Status: "done"}}},
		Result{Out: "/tmp/x", HasBundle: true}, pub)
	if len(pub.jobs) != 1 || pub.jobs[0].Repo != "Rzq12/test123" {
		t.Fatalf("publish jobs = %+v", pub.jobs)
	}
	want := []call{{"report", "a", "PR dibuka: https://github.com/Rzq12/test123/pull/7"}}
	if !equalCalls(b.calls, want) {
		t.Fatalf("calls = %v, mau %v", b.calls, want)
	}
}

func TestPublishMovesForgottenTicketToTesting(t *testing.T) {
	pub := &fakePublisher{url: "https://github.com/x/y/pull/2"}
	b := finish(t, Ticket{ID: "a", Title: "a", Status: "in_progress", AIAllowed: true, Sessions: []Session{{ID: "s1", Status: "running"}}},
		Result{Out: "/tmp/x", HasBundle: true}, pub)
	want := []call{
		{"fail", "s1", "sandbox selesai tanpa menutup sesi"},
		{"report", "a", "PR dibuka: https://github.com/x/y/pull/2"},
		{"move", "a", "testing"},
	}
	if !equalCalls(b.calls, want) {
		t.Fatalf("calls = %v, mau %v", b.calls, want)
	}
}

func TestPublishFailureParksTicket(t *testing.T) {
	pub := &fakePublisher{err: errors.New("push ditolak")}
	b := finish(t, Ticket{ID: "a", Title: "a", Status: "testing", AIAllowed: true, Sessions: []Session{{ID: "s1", Status: "done"}}},
		Result{Out: "/tmp/x", HasBundle: true}, pub)
	want := []call{{"report", "a", "gagal menerbitkan PR: push ditolak"}, {"move", "a", "pending"}}
	if !equalCalls(b.calls, want) {
		t.Fatalf("calls = %v, mau %v", b.calls, want)
	}
}

func TestNoPublishWithoutCleanRun(t *testing.T) {
	cases := map[string]Result{
		"exit 1":       {ExitCode: 1, Out: "/tmp/x", HasBundle: true},
		"timeout":      {TimedOut: true, ExitCode: -1, Out: "/tmp/x", HasBundle: true},
		"tanpa bundle": {Out: "/tmp/x"},
	}
	for name, res := range cases {
		t.Run(name, func(t *testing.T) {
			pub := &fakePublisher{url: "u"}
			finish(t, Ticket{ID: "a", Title: "a", Status: "in_progress", AIAllowed: true}, res, pub)
			if len(pub.jobs) != 0 {
				t.Fatalf("tidak boleh publish: %+v", pub.jobs)
			}
		})
	}
}

func TestNoPublishAfterRevoke(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{{ID: "a", Title: "a", Status: "backlog", AIAllowed: true, Repo: "x/y"}}}
	s := &fakeSandbox{}
	pub := &fakePublisher{url: "u"}
	r := newRunner(b, s)
	r.Publisher = pub
	r.Tick(context.Background())
	b.tickets = []Ticket{{ID: "a", Title: "a", Status: "in_progress"}}
	r.Tick(context.Background())
	s.done <- Result{Out: "/tmp/x", HasBundle: true}
	r.Tick(context.Background())
	if len(pub.jobs) != 0 {
		t.Fatal("izin dicabut: hasil tidak boleh diterbitkan")
	}
}
