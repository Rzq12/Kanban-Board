package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// gitPublisher pushes the branch from the sandbox's bundle and opens a PR. The
// write token stays in the runner's environment: git reads it through a
// credential helper and gh reads GH_TOKEN, so it never appears in arguments.
type gitPublisher struct {
	Remote   func(repo string) string
	Branches func(ctx context.Context, repo, prefix string) ([]branchInfo, error)
	CreatePR func(ctx context.Context, repo, branch, title, body string) (string, error)
}

func newGitPublisher() gitPublisher {
	return gitPublisher{
		Remote:   githubRemote,
		Branches: ghBranches,
		CreatePR: ghCreatePR,
	}
}

// credentialHelper answers git with the token from GH_TOKEN at run time.
const credentialHelper = `!f() { echo username=x-access-token; echo "password=$GH_TOKEN"; }; f`

// cloneRepo clones remote into dir on the host with the runner's token. The
// credential helper is passed per command, so the token is not stored in the
// clone that is later copied into the sandbox.
func cloneRepo(ctx context.Context, remote, dir string) error {
	cmd := exec.CommandContext(ctx, "git", "-c", "credential.helper=", "-c", "credential.helper="+credentialHelper,
		"clone", "--quiet", remote, dir)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("clone: %v: %s", err, redact(strings.TrimSpace(string(out))))
	}
	return nil
}

func githubRemote(repo string) string { return "https://github.com/" + repo + ".git" }

func (p gitPublisher) Publish(ctx context.Context, j Job, outDir string) (string, error) {
	if !strings.HasPrefix(j.Branch, "ai/") {
		return "", fmt.Errorf("branch %q bukan branch ai/", j.Branch)
	}
	tmp, err := os.MkdirTemp("", "kanban-publish-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)

	run := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", tmp}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%v: %s", err, redact(strings.TrimSpace(string(out))))
		}
		return nil
	}
	if err := run("init", "-q"); err != nil {
		return "", fmt.Errorf("git init: %w", err)
	}
	ref := "refs/heads/" + j.Branch
	if err := run("fetch", "-q", filepath.Join(outDir, "repo.bundle"), ref+":"+ref); err != nil {
		return "", fmt.Errorf("baca bundle: %w", err)
	}
	if err := run("-c", "credential.helper=", "-c", "credential.helper="+credentialHelper,
		"push", "-q", p.Remote(j.Repo), ref+":"+ref); err != nil {
		return "", fmt.Errorf("push %s: %w", j.Branch, err)
	}
	if j.PR != "" {
		return j.PR, nil // the push updated it
	}

	title, body := prText(outDir, j)
	url, err := p.CreatePR(ctx, j.Repo, j.Branch, title, body)
	if err != nil {
		return "", fmt.Errorf("buka PR: %w", err)
	}
	return url, nil
}

// prText reads the title (first line) and body the agent wrote to pr.md, with
// the ticket title as a fallback.
func prText(outDir string, j Job) (title, body string) {
	raw, _ := os.ReadFile(filepath.Join(outDir, "pr.md"))
	text := strings.TrimSpace(string(raw))
	first, rest, _ := strings.Cut(text, "\n")
	title = strings.TrimSpace(strings.TrimLeft(first, "# "))
	if title == "" {
		title = j.Title
	}
	if len(title) > 200 {
		title = title[:200]
	}
	body = strings.TrimSpace(rest)
	if body != "" {
		body += "\n\n"
	}
	body += fmt.Sprintf("Dikerjakan otomatis oleh kanban-runner untuk tiket `%s`.\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)", j.TicketID)
	return title, body
}

func ghCreatePR(ctx context.Context, repo, branch, title, body string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", "pr", "create", "-R", repo, "--head", branch, "--title", title, "--body-file", "-")
	cmd.Stdin = strings.NewReader(body)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, redact(strings.TrimSpace(string(out))))
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return "", fmt.Errorf("gh tidak mengembalikan URL PR")
	}
	return fields[len(fields)-1], nil
}
