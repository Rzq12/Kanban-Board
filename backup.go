package main

// Backups: a daily copy of the database next to the board, so a bad edit, a
// failed migration, or a damaged file does not cost the whole board.

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"
)

const (
	backupEvery  = 24 * time.Hour
	backupCheck  = 10 * time.Minute // also how soon a failed backup is retried
	backupLayout = "20060102-150405"
)

// backupName matches only the files written here, so pruning never touches
// anything else someone keeps in the folder.
var backupName = regexp.MustCompile(`^kanban-(\d{8}-\d{6})\.db$`)

// backups lists the backup files in dir, oldest first.
func backups(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && backupName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names) // the timestamp in the name sorts by age
	return names, nil
}

// backup writes a verified copy of the database to dir and returns its path.
// VACUUM INTO reads a consistent snapshot, including what is still in the WAL.
func (s *Store) backup(ctx context.Context, dir string, now time.Time) (string, error) {
	path := filepath.Join(dir, "kanban-"+now.UTC().Format(backupLayout)+".db")
	tmp := filepath.Join(dir, "kanban-backup.tmp")
	os.Remove(tmp) // left behind if the last run was killed; VACUUM INTO does not overwrite
	defer os.Remove(tmp)
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		return "", err
	}
	if err := checkBackup(ctx, tmp); err != nil {
		return "", err
	}
	return path, os.Rename(tmp, path)
}

func checkBackup(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	var result string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("hasil backup rusak: %s", result)
	}
	return nil
}

// backupIfDue makes a backup when the newest one is older than backupEvery,
// then deletes the oldest ones beyond keep. It returns "" when none was due.
func (s *Store) backupIfDue(ctx context.Context, dir string, keep int, now time.Time) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	names, err := backups(dir)
	if err != nil {
		return "", err
	}
	if len(names) > 0 {
		last, err := time.Parse(backupLayout, backupName.FindStringSubmatch(names[len(names)-1])[1])
		if err == nil && now.Sub(last) < backupEvery {
			return "", nil
		}
	}
	path, err := s.backup(ctx, dir, now)
	if err != nil {
		return "", err
	}
	names, err = backups(dir)
	if err != nil {
		return path, err
	}
	for _, name := range names[:max(0, len(names)-keep)] {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return path, err
		}
	}
	return path, nil
}

// runBackups keeps dir up to date until ctx ends. The age of the newest file
// decides when the next one is due, so restarts neither skip nor pile up backups.
func (s *Store) runBackups(ctx context.Context, dir string, keep int) {
	t := time.NewTicker(backupCheck)
	defer t.Stop()
	for {
		path, err := s.backupIfDue(ctx, dir, keep, time.Now())
		if path != "" {
			log.Printf("backup tersimpan: %s", path)
		}
		if err != nil {
			log.Printf("backup gagal: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
