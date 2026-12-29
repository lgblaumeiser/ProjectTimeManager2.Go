package sqlite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
	sqlite3 "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
)

func TestCreateBookingsDoesNotReadActivityTextFields(t *testing.T) {
	ctx := context.Background()
	opened, err := Open(ctx, filepath.Join(t.TempDir(), "bookings.db"))
	if err != nil {
		t.Fatal(err)
	}
	store := opened.(*Store)
	defer store.Close()
	var activity domain.Activity
	if err := store.WithinTx(ctx, func(repo domain.Repository) (err error) {
		activity, err = repo.CreateActivity(ctx, "alice", domain.Activity{ActivityName: strings.Repeat("x", 1024*1024)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn, err := store.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(func(raw any) error {
		return raw.(driver.Conn).Raw().SetAuthorizer(func(action sqlite3.AuthorizerActionCode, table, column, schema, inner string) sqlite3.AuthorizerReturnCode {
			if action == sqlite3.AUTH_READ && table == "activities" && (column == "project_name" || column == "activity_name" || column == "project_id" || column == "activity_id") {
				return sqlite3.AUTH_DENY
			}
			return sqlite3.AUTH_OK
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		for index := 0; index < 64; index++ {
			if _, err := repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("creating bookings must not read activity text: %v", err)
	}
}

func TestReservedConnectionRawBlobTransactionRollback(t *testing.T) {
	ctx := context.Background()
	opened, err := Open(ctx, filepath.Join(t.TempDir(), "blob.db"))
	if err != nil {
		t.Fatal(err)
	}
	store := opened.(*Store)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, statement := range []string{
		"CREATE TABLE blob_parents (id INTEGER PRIMARY KEY)",
		"CREATE TABLE blob_children (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES blob_parents(id), payload BLOB)",
		"INSERT INTO blob_parents(id) VALUES (1)",
		"INSERT INTO blob_children(id, parent_id, payload) VALUES (1, 1, zeroblob(4))",
	} {
		if _, err := store.db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := store.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := conn.Raw(func(raw any) error {
		native, ok := raw.(driver.Conn)
		if !ok {
			return fmt.Errorf("driver connection %T does not expose native Raw", raw)
		}
		blob, err := native.Raw().OpenBlob("main", "blob_children", "payload", 1, true)
		if err != nil {
			return err
		}
		defer blob.Close()
		_, err = blob.Write([]byte("data"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var payload []byte
	if err := tx.QueryRowContext(ctx, "SELECT payload FROM blob_children WHERE id = 1").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(payload, []byte("data")) {
		t.Fatalf("transaction sees payload %q, want data", payload)
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO blob_children(id, parent_id, payload) VALUES (2, 999, zeroblob(4))")
	if !errors.Is(err, sqlite3.CONSTRAINT_FOREIGNKEY) {
		t.Fatalf("foreign key error = %v, want SQLITE_CONSTRAINT_FOREIGNKEY", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, "SELECT payload FROM blob_children WHERE id = 1").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(payload, []byte{0, 0, 0, 0}) {
		t.Fatalf("payload after rollback = %v, want four zero bytes", payload)
	}
	var count int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM blob_children WHERE id = 2").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("foreign-key-violating rows after rollback = %d, want 0", count)
	}
}

func TestContendedWriteBusyTimeoutPreservesSQLiteError(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "busy.db")
	first, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.(*Store).Close()
	second, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.(*Store).Close()
	if _, err := first.(*Store).db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer first.(*Store).db.ExecContext(ctx, "ROLLBACK")
	deadline, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err = second.WithinTx(deadline, func(repo domain.Repository) error {
		_, err := repo.CreateActivity(deadline, "alice", domain.Activity{})
		return err
	})
	if !errors.Is(err, sqlite3.BUSY) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("busy timeout error = %v, want SQLite busy without context deadline", err)
	}
}
