package main

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// dockerSandbox runs each job in a throwaway container with no host volumes,
// no docker socket and no capabilities. Secrets reach the container as
// "-e NAME" so their values never show up in the process list.
type dockerSandbox struct {
	Image   string
	Timeout time.Duration
}

const containerPrefix = "kanban-ai-"

func (d dockerSandbox) args(j Job) []string {
	return []string{
		"run", "--rm", "--name", containerPrefix + j.TicketID,
		"--memory", "4g", "--cpus", "2", "--pids-limit", "512",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"-e", "TICKET_ID=" + j.TicketID, "-e", "REPO=" + j.Repo, "-e", "BRANCH=" + j.Branch, "-e", "TICKET_TITLE=" + j.Title,
		"-e", "BOARD_URL", "-e", "BOARD_USER", "-e", "BOARD_PASS", "-e", "GH_TOKEN", "-e", "CLAUDE_CODE_OAUTH_TOKEN",
		d.Image,
	}
}

func (d dockerSandbox) Start(ctx context.Context, j Job) <-chan Result {
	done := make(chan Result, 1)
	go func() {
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
			logOutput(j.TicketID, tail)
		}
		done <- res
	}()
	return done
}

func (d dockerSandbox) Kill(ticketID string) {
	exec.Command("docker", "kill", containerPrefix+ticketID).Run()
}

// killStale stops sandboxes left over from a runner that crashed.
func killStale() {
	out, err := exec.Command("docker", "ps", "-q", "--filter", "name=^"+containerPrefix).Output()
	if err != nil {
		return
	}
	for _, id := range strings.Fields(string(out)) {
		exec.Command("docker", "kill", id).Run()
	}
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
