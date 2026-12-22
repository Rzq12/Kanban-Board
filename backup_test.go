package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestBackupHoldsTheBoard(t *testing.T) {
	s := newTestServer(t)
	store := openTestStore(t, s.path)
	tk := s.createTicket(map[string]any{"title": "Penting", "acceptance": []map[string]any{{"text": "a", "done": true}}})
	s.do("POST", "/api/tickets/"+tk.ID+"/sessions", map[string]any{"agent": "claude"}, nil)

	dir := t.TempDir()
	// A run that was killed halfway must not block later backups.
	if err := os.WriteFile(filepath.Join(dir, "kanban-backup.tmp"), []byte("setengah jadi"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := store.backupIfDue(t.Context(), dir, 3, time.Now())
	if err != nil || path == "" {
		t.Fatalf("backup: %q %v", path, err)
	}

	if _, err := os.Stat(filepath.Join(dir, "kanban-backup.tmp")); !os.IsNotExist(err) {
		t.Errorf("file sementara tertinggal: %v", err)
	}

	// Restoring is just opening the copy.
	restored := openTestStore(t, path)
	got, err := restored.ticket(tk.ID)
	if err != nil || got.Title != "Penting" || len(got.Sessions) != 1 || !got.Acceptance[0].Done {
		t.Fatalf("isi backup: %+v %v", got, err)
	}
}

func TestBackupScheduleAndPruning(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "kanban.db"))
	dir := t.TempDir()
	other := []string{"catatan.txt", "kanban.db", "kanban-manual.db"}
	for _, name := range other {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	start := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	for day := range 5 {
		now := start.AddDate(0, 0, day)
		if path, err := store.backupIfDue(t.Context(), dir, 3, now); err != nil || path == "" {
			t.Fatalf("hari %d: %q %v", day, path, err)
		}
		if path, err := store.backupIfDue(t.Context(), dir, 3, now.Add(23*time.Hour)); err != nil || path != "" {
			t.Fatalf("hari %d, belum waktunya: %q %v", day, path, err)
		}
	}

	names, err := backups(dir)
	want := []string{"kanban-20261203-030000.db", "kanban-20261204-030000.db", "kanban-20261205-030000.db"}
	if err != nil || !slices.Equal(names, want) {
		t.Fatalf("backup tersisa %v (%v), mau %v", names, err, want)
	}
	for _, name := range other {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("file lain ikut terhapus: %v", err)
		}
	}
}

func TestBackupFailureKeepsOldBackups(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "kanban.db"))
	dir := filepath.Join(t.TempDir(), "backup") // created on first use
	now := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	if _, err := store.backupIfDue(t.Context(), dir, 1, now); err != nil {
		t.Fatal(err)
	}
	store.Close()
	if path, err := store.backupIfDue(t.Context(), dir, 1, now.AddDate(0, 0, 1)); err == nil || path != "" {
		t.Fatalf("backup dari database tertutup: %q %v", path, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "kanban-20261201-030000.db" {
		t.Fatalf("isi folder setelah gagal: %v", entries)
	}
}
