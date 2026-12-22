package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestDockerArgsKeepSecretsOut(t *testing.T) {
	t.Setenv("GH_TOKEN", "ghp_secret")
	t.Setenv("GH_READ_TOKEN", "github_pat_readsecret")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "sk-ant-oat-secret")
	t.Setenv("BOARD_PASS", "boardpass")
	d := dockerSandbox{Image: "kanban-sandbox:latest", Timeout: time.Hour}
	args := d.args(Job{TicketID: "abc", Title: "Judul", Repo: "Rzq12/test123", Branch: "ai/abc-judul", PR: "https://github.com/Rzq12/test123/pull/3"})
	joined := strings.Join(args, " ")

	for _, secret := range []string{"ghp_secret", "github_pat_readsecret", "sk-ant-oat-secret", "boardpass"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("rahasia bocor ke argumen: %s", joined)
		}
	}
	for _, want := range []string{
		"create --name kanban-ai-abc", "--memory 4g", "--cpus 2", "--pids-limit 512",
		"--cap-drop ALL", "--security-opt no-new-privileges",
		"-e TICKET_ID=abc", "-e REPO=Rzq12/test123", "-e BRANCH=ai/abc-judul", "-e TICKET_TITLE=Judul",
		"-e PR_URL=https://github.com/Rzq12/test123/pull/3",
		"-e BOARD_URL", "-e BOARD_USER", "-e BOARD_PASS", "-e CLAUDE_CODE_OAUTH_TOKEN",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("argumen tidak memuat %q: %s", want, joined)
		}
	}
	if args[len(args)-1] != "kanban-sandbox:latest" {
		t.Errorf("image harus argumen terakhir: %s", joined)
	}
	for i, a := range args {
		if a == "--rm" {
			t.Fatal("container harus tetap ada sampai hasilnya disalin")
		}
		if strings.HasPrefix(a, "GH_") && i > 0 && args[i-1] == "-e" {
			t.Fatalf("token GitHub tidak boleh masuk sandbox: %s", joined)
		}
		if a == "-v" || a == "--volume" || a == "--mount" || a == "--privileged" || strings.Contains(a, "docker.sock") {
			t.Fatalf("sandbox tidak boleh punya volume host atau hak istimewa: %s", joined)
		}
	}
}

func TestDeletedTicketNeedsNoCleanup(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{{ID: "a", Title: "a", Status: "backlog", AIAllowed: true}}}
	s := &fakeSandbox{}
	r := newRunner(b, s)
	r.Tick(t.Context())
	b.tickets = nil
	r.Tick(t.Context())
	s.done <- Result{ExitCode: 137}
	r.Tick(t.Context())
	if len(s.killed) != 1 || len(b.calls) != 0 {
		t.Fatalf("killed %v calls %v", s.killed, b.calls)
	}
}

func TestShutdownParksRunningTicket(t *testing.T) {
	b := &fakeBoard{tickets: []Ticket{{ID: "a", Title: "a", Status: "backlog", AIAllowed: true}}}
	s := &fakeSandbox{}
	r := newRunner(b, s)
	r.Tick(t.Context())
	b.tickets = []Ticket{{ID: "a", Title: "a", Status: "in_progress", AIAllowed: true, Sessions: []Session{{ID: "s1", Status: "running"}}}}
	s.done <- Result{ExitCode: 137}
	r.Shutdown(t.Context())
	want := []call{{"fail", "s1", "dihentikan: runner berhenti"}, {"move", "a", "pending"}}
	if len(s.killed) != 1 || !equalCalls(b.calls, want) {
		t.Fatalf("killed %v calls %v", s.killed, b.calls)
	}
}

func TestShutdownRemovesSandboxOutput(t *testing.T) {
	out := t.TempDir() + "/out"
	os.Mkdir(out, 0o755)
	b := &fakeBoard{tickets: []Ticket{{ID: "a", Title: "a", Status: "backlog", AIAllowed: true}}}
	s := &fakeSandbox{}
	r := newRunner(b, s)
	r.Tick(t.Context())
	s.done <- Result{ExitCode: 137, Out: out, HasBundle: true}
	r.Shutdown(t.Context())
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("folder hasil sandbox tertinggal: %v", err)
	}
}
