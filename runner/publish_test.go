package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// sandboxOutput builds what the sandbox leaves in /work/out: a bundle with one
// commit on branch, and optionally pr.md.
func sandboxOutput(t *testing.T, branch, prMD string) (out, remote string) {
	t.Helper()
	root := t.TempDir()
	remote = filepath.Join(root, "remote.git")
	git(t, root, "init", "-q", "--bare", "-b", "main", remote)
	work := filepath.Join(root, "work")
	git(t, root, "clone", "-q", remote, work)
	git(t, work, "commit", "-q", "--allow-empty", "-m", "awal")
	git(t, work, "push", "-q", "origin", "HEAD:main")
	git(t, work, "checkout", "-q", "-b", branch)
	os.WriteFile(filepath.Join(work, "HELLO.md"), []byte("halo\n"), 0o644)
	git(t, work, "add", ".")
	git(t, work, "commit", "-q", "-m", "docs: tambah HELLO.md")
	out = filepath.Join(root, "out")
	os.Mkdir(out, 0o755)
	git(t, work, "bundle", "create", "-q", filepath.Join(out, "repo.bundle"), branch)
	if prMD != "" {
		os.WriteFile(filepath.Join(out, "pr.md"), []byte(prMD), 0o644)
	}
	return out, remote
}

func TestPublishPushesBranchAndOpensPR(t *testing.T) {
	out, remote := sandboxOutput(t, "ai/abc-hello", "# docs: tambah HELLO.md\n\nMenambah file sapaan.\n")
	var gotRepo, gotBranch, gotTitle, gotBody string
	p := gitPublisher{
		Remote: func(string) string { return remote },
		CreatePR: func(_ context.Context, repo, branch, title, body string) (string, error) {
			gotRepo, gotBranch, gotTitle, gotBody = repo, branch, title, body
			return "https://github.com/Rzq12/test123/pull/3", nil
		},
	}
	url, err := p.Publish(context.Background(), Job{TicketID: "abc", Title: "Hello", Repo: "Rzq12/test123", Branch: "ai/abc-hello"}, out)
	if err != nil {
		t.Fatal(err)
	}
	if url != "https://github.com/Rzq12/test123/pull/3" {
		t.Fatalf("url = %q", url)
	}
	if git(t, remote, "log", "-1", "--format=%s", "ai/abc-hello") != "docs: tambah HELLO.md" {
		t.Fatal("branch tidak sampai di remote")
	}
	if git(t, remote, "log", "-1", "--format=%s", "main") != "awal" {
		t.Fatal("main tidak boleh berubah")
	}
	if gotRepo != "Rzq12/test123" || gotBranch != "ai/abc-hello" || gotTitle != "docs: tambah HELLO.md" ||
		!strings.Contains(gotBody, "Menambah file sapaan.") || !strings.Contains(gotBody, "abc") {
		t.Fatalf("PR = %q %q %q %q", gotRepo, gotBranch, gotTitle, gotBody)
	}
}

func TestPublishDefaultsPRText(t *testing.T) {
	out, remote := sandboxOutput(t, "ai/abc-x", "")
	var title, body string
	p := gitPublisher{
		Remote:   func(string) string { return remote },
		CreatePR: func(_ context.Context, _, _, ti, bo string) (string, error) { title, body = ti, bo; return "u", nil },
	}
	if _, err := p.Publish(context.Background(), Job{TicketID: "abc", Title: "Tambah sapaan", Repo: "a/b", Branch: "ai/abc-x"}, out); err != nil {
		t.Fatal(err)
	}
	if title != "Tambah sapaan" || !strings.Contains(body, "abc") {
		t.Fatalf("title %q body %q", title, body)
	}
}

func TestPublishOnlyAIBranches(t *testing.T) {
	out, remote := sandboxOutput(t, "main2", "")
	p := gitPublisher{Remote: func(string) string { return remote },
		CreatePR: func(context.Context, string, string, string, string) (string, error) {
			t.Fatal("PR tidak boleh dibuat")
			return "", nil
		}}
	if _, err := p.Publish(context.Background(), Job{TicketID: "abc", Repo: "a/b", Branch: "main"}, out); err == nil {
		t.Fatal("branch di luar ai/ harus ditolak")
	}
}

func TestPublishPushFailure(t *testing.T) {
	out, _ := sandboxOutput(t, "ai/abc-x", "")
	p := gitPublisher{Remote: func(string) string { return filepath.Join(t.TempDir(), "tidak-ada.git") },
		CreatePR: func(context.Context, string, string, string, string) (string, error) {
			t.Fatal("PR tidak boleh dibuat")
			return "", nil
		}}
	if _, err := p.Publish(context.Background(), Job{TicketID: "abc", Repo: "a/b", Branch: "ai/abc-x"}, out); err == nil || !strings.Contains(err.Error(), "push") {
		t.Fatalf("err = %v", err)
	}
}

func TestCloneLeavesNoToken(t *testing.T) {
	_, remote := sandboxOutput(t, "ai/abc-x", "")
	t.Setenv("GH_TOKEN", "ghp_rahasiaHost123")
	dir := filepath.Join(t.TempDir(), "repo")
	if err := cloneRepo(context.Background(), remote, dir); err != nil {
		t.Fatal(err)
	}
	if git(t, dir, "log", "-1", "--format=%s", "origin/main") != "awal" {
		t.Fatal("clone tidak berisi main")
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "refs", "remotes", "origin", "HEAD")); err != nil {
		t.Fatal("origin/HEAD dibutuhkan entrypoint untuk menghitung commit baru")
	}
	cfg, _ := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if strings.Contains(string(cfg), "ghp_") || strings.Contains(string(cfg), "credential") || strings.Contains(string(cfg), "GH_TOKEN") {
		t.Fatalf("clone menyimpan kredensial:\n%s", cfg)
	}
}
