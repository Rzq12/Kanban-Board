package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// dockerSandbox runs each job in a throwaway container with no host volumes,
// no docker socket and no capabilities. Secrets reach the container as
// "-e NAME" so their values never show up in the process list. The sandbox
// gets only the read-only GitHub token; the runner keeps the write token.
type dockerSandbox struct {
	Image   string
	Network string // dedicated network, so a host firewall can confine sandboxes
	Timeout time.Duration
}

const containerPrefix = "kanban-ai-"

func (d dockerSandbox) args(j Job) []string {
	a := []string{"run", "--name", containerPrefix + j.TicketID}
	if d.Network != "" {
		a = append(a, "--network", d.Network)
	}
	return append(a,
		"--memory", "4g", "--cpus", "2", "--pids-limit", "512",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"-e", "TICKET_ID="+j.TicketID, "-e", "REPO="+j.Repo, "-e", "BRANCH="+j.Branch, "-e", "TICKET_TITLE="+j.Title,
		"-e", "BOARD_URL", "-e", "BOARD_USER", "-e", "BOARD_PASS", "-e", "GH_READ_TOKEN", "-e", "CLAUDE_CODE_OAUTH_TOKEN",
		d.Image,
	)
}

func (d dockerSandbox) Start(ctx context.Context, j Job) <-chan Result {
	done := make(chan Result, 1)
	go func() {
		name := containerPrefix + j.TicketID
		exec.Command("docker", "rm", "-f", name).Run() // leftover from an earlier run of this ticket
		ctx, cancel := context.WithTimeout(ctx, d.Timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "docker", d.args(j)...)
		// Killing the docker CLI would leave the container running: stop the container instead.
		cmd.Cancel = func() error { d.Kill(j.TicketID); return nil }
		cmd.WaitDelay = 30 * time.Second
		out, err := cmd.CombinedOutput()
		res := Result{}
		var exit *exec.ExitError
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			res = Result{TimedOut: true, ExitCode: -1}
		case errors.As(err, &exit):
			res.ExitCode = exit.ExitCode()
		case err != nil:
			res = Result{Err: err, ExitCode: -1}
		}
		if tail := lastLines(string(out), 20); tail != "" {
			logOutput(j.TicketID, redact(tail))
		}
		res.Out, res.HasBundle = collect(name)
		exec.Command("docker", "rm", "-f", name).Run()
		done <- res
	}()
	return done
}

func (d dockerSandbox) Kill(ticketID string) {
	exec.Command("docker", "kill", containerPrefix+ticketID).Run()
}

// collect copies the container's /work/out to a host temp dir. It returns ""
// when there is nothing to copy.
func collect(name string) (dir string, hasBundle bool) {
	tmp, err := os.MkdirTemp("", "kanban-out-")
	if err != nil {
		return "", false
	}
	if err := exec.Command("docker", "cp", name+":/work/out", tmp).Run(); err != nil {
		os.RemoveAll(tmp)
		return "", false
	}
	_, err = os.Stat(filepath.Join(tmp, "out", "repo.bundle"))
	return filepath.Join(tmp, "out"), err == nil
}

// killStale removes sandboxes left over from a runner that died and returns
// their ticket ids, so their tickets can be parked.
func killStale() []string {
	out, err := exec.Command("docker", "ps", "-a", "--format", "{{.Names}}", "--filter", "name=^"+containerPrefix).Output()
	if err != nil {
		return nil
	}
	var ids []string
	for _, name := range strings.Fields(string(out)) {
		exec.Command("docker", "rm", "-f", name).Run()
		ids = append(ids, strings.TrimPrefix(name, containerPrefix))
	}
	return ids
}

var tokenPattern = regexp.MustCompile(`(ghp|gho|ghs|ghu)_[A-Za-z0-9]+|github_pat_[A-Za-z0-9_]+|sk-ant-[A-Za-z0-9_-]+`)

// redact hides tokens before sandbox output reaches the journal.
func redact(s string) string {
	s = tokenPattern.ReplaceAllString(s, "[disensor]")
	for _, k := range []string{"BOARD_PASS", "GH_TOKEN", "GH_READ_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"} {
		if v := os.Getenv(k); len(v) >= 6 {
			s = strings.ReplaceAll(s, v, "[disensor]")
		}
	}
	return s
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
