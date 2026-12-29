package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

func TestConnectionSettingsAndForeignKey(t *testing.T) {
	ctx := context.Background()
	opened, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	store := opened.(*Store)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for pragma, want := range map[string]int{"foreign_keys": 1, "busy_timeout": 250} {
		var got int
		if err := store.db.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s = %d, want %d", pragma, got, want)
		}
	}
	var mode string
	if err := store.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q", mode)
	}
	var activity domain.Activity
	if err := store.WithinTx(ctx, func(repo domain.Repository) (err error) {
		activity, err = repo.CreateActivity(ctx, "bob", domain.Activity{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, "INSERT INTO bookings(user_id, day, start_minute, activity_id, comment) VALUES (?, ?, ?, ?, ?)", "alice", "2026-12-29", 0, activity.ID, "")
	if err == nil {
		t.Fatal("database accepted a cross-user foreign key")
	}
}

func TestUnknownMigrationIsRejected(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	opened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	store := opened.(*Store)
	if _, err := store.db.ExecContext(ctx, "INSERT INTO schema_migrations(version) VALUES (?)", "999_future.sql"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(ctx, path); err == nil {
		reopened.(*Store).Close()
		t.Fatal("database with unknown migration was accepted")
	}
}

func TestUnknownMigrationPreservesJournalMode(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"PRAGMA journal_mode=DELETE",
		"CREATE TABLE schema_migrations (version TEXT PRIMARY KEY)",
		"INSERT INTO schema_migrations(version) VALUES ('999_future.sql')",
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	opened, err := Open(ctx, path)
	if err == nil {
		opened.(*Store).Close()
		t.Fatal("database with unknown migration was accepted")
	}
	if !strings.Contains(err.Error(), "999_future.sql") {
		t.Fatalf("unexpected error: %v", err)
	}

	db, err = sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "delete" {
		t.Fatalf("journal_mode = %q, want delete", mode)
	}
}

func TestFailedMigrationRollsBack(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"PRAGMA journal_mode=DELETE",
		"CREATE TABLE bookings (marker TEXT NOT NULL)",
		"INSERT INTO bookings(marker) VALUES ('preserved')",
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	opened, err := Open(ctx, path)
	if err == nil {
		opened.(*Store).Close()
		t.Fatal("database with conflicting bookings table was accepted")
	}
	if !strings.Contains(err.Error(), "migration 001_initial.sql") {
		t.Fatalf("unexpected error: %v", err)
	}

	db, err = sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('activities', 'schema_migrations')").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("migration left %d tables behind", count)
	}
	var marker string
	if err := db.QueryRowContext(ctx, "SELECT marker FROM bookings").Scan(&marker); err != nil {
		t.Fatal(err)
	}
	if marker != "preserved" {
		t.Fatalf("marker = %q, want preserved", marker)
	}
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "delete" {
		t.Fatalf("journal_mode = %q, want delete", mode)
	}
}
