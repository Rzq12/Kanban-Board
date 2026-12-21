// Command kanban-runner works the board's AI-allowed tickets, one at a time,
// each in a throwaway Docker sandbox.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

var logger = log.New(os.Stderr, "", log.LstdFlags)

func logOutput(ticketID, tail string) {
	logger.Printf("tiket %s: output sandbox (akhir):\n%s", ticketID, tail)
}

func duration(name, def string) time.Duration {
	v := os.Getenv(name)
	if v == "" {
		v = def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		logger.Fatalf("%s tidak valid: %q", name, v)
	}
	return d
}

func main() {
	var missing []string
	for _, k := range []string{"BOARD_URL", "BOARD_USER", "BOARD_PASS", "GH_TOKEN", "GH_READ_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"} {
		if os.Getenv(k) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		logger.Fatalf("env wajib belum diisi: %s", strings.Join(missing, ", "))
	}
	image := os.Getenv("SANDBOX_IMAGE")
	if image == "" {
		image = "kanban-sandbox:latest"
	}
	timeout, poll := duration("TIMEOUT", "60m"), duration("POLL", "60s")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	orphans := killStale()
	r := &Runner{
		Board: &httpBoard{
			Base: strings.TrimRight(os.Getenv("BOARD_URL"), "/"), User: os.Getenv("BOARD_USER"), Pass: os.Getenv("BOARD_PASS"),
			Client: &http.Client{Timeout: 30 * time.Second},
		},
		Publisher: newGitPublisher(),
		Sandbox:   dockerSandbox{Image: image, Network: os.Getenv("SANDBOX_NETWORK"), Timeout: timeout},
		Timeout:   timeout,
		Log:       logger,
	}
	r.Recover(orphans)
	logger.Printf("kanban-runner jalan: board %s, image %s, timeout %s, poll %s", os.Getenv("BOARD_URL"), image, timeout, poll)

	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		r.Tick(ctx)
		select {
		case <-ctx.Done():
			// The sandbox context is already cancelled; park the ticket with a fresh one.
			sctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			r.Shutdown(sctx)
			cancel()
			logger.Print("kanban-runner berhenti")
			return
		case <-t.C:
		}
	}
}
