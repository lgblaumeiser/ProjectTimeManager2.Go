package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/sqlite"
)

type blockingReadStore struct {
	domain.Store
	entered chan struct{}
	release chan struct{}
}

type cancelAfterChecks struct {
	context.Context
	cancel    context.CancelFunc
	remaining int
}

func (ctx *cancelAfterChecks) Err() error {
	ctx.remaining--
	if ctx.remaining == 0 {
		ctx.cancel()
	}
	return ctx.Context.Err()
}

type rejectingTransactionStore struct{ domain.Store }

func (store rejectingTransactionStore) WithinTx(context.Context, func(domain.Repository) error) error {
	return errors.New("transaction entered")
}

type cancelingArchiveSource struct{ cancel context.CancelFunc }

func (source cancelingArchiveSource) WalkActivities(context.Context, domain.UserID, int, func(domain.Activity) error) error {
	return nil
}

func (source cancelingArchiveSource) WalkBookings(context.Context, domain.UserID, int, func(domain.Booking) error) error {
	source.cancel()
	return nil
}

func TestBackupCancellationDuringPreparation(t *testing.T) {
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	entry, err := writer.Create("backup.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte(`{"version":1,"activities":[],"bookings":[]}`)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &cancelAfterChecks{Context: base, cancel: cancel, remaining: 5}
	if err := New(rejectingTransactionStore{}).Restore(ctx, "alice", buffer.Bytes()); !errors.Is(err, context.Canceled) {
		t.Fatalf("restore preparation returned %v, want context cancellation", err)
	}
	exportCtx, cancelExport := context.WithCancel(context.Background())
	defer cancelExport()
	limits := archiveLimits{archiveSize: maxArchiveSize, jsonSize: maxJSONSize}
	if _, err := encodeArchive(exportCtx, cancelingArchiveSource{cancel: cancelExport}, "alice", limits); !errors.Is(err, context.Canceled) {
		t.Fatalf("export preparation returned %v, want context cancellation", err)
	}
}

func (store blockingReadStore) Read(ctx context.Context, fn func(domain.Repository) error) error {
	store.entered <- struct{}{}
	select {
	case <-store.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestDirectBackupCallsWaitAndHonorCancellation(t *testing.T) {
	store := blockingReadStore{entered: make(chan struct{}, 2), release: make(chan struct{})}
	firstDone := make(chan struct{})
	go func() { defer close(firstDone); _, _ = New(store).Export(context.Background(), "alice") }()
	defer func() { close(store.release); <-firstDone }()
	<-store.entered
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := New(store).Export(ctx, "bob"); result <- err }()
	select {
	case <-store.entered:
		t.Fatal("second direct backup entered store while the first was active")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled backup returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled backup remained blocked")
	}
}

func TestCanceledBackupStopsBeforeProcessing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := New(nil).Restore(ctx, "alice", []byte("invalid")); !errors.Is(err, context.Canceled) {
		t.Fatalf("restore returned %v, want context cancellation", err)
	}
	limits := archiveLimits{archiveSize: maxArchiveSize, jsonSize: maxJSONSize}
	if _, err := encodeArchive(ctx, archiveRepository{}, "alice", limits); !errors.Is(err, context.Canceled) {
		t.Fatalf("export encoding returned %v, want context cancellation", err)
	}
}

func TestExportExactJSONLimitWithUnicodeAndBookings(t *testing.T) {
	end := domain.MinuteOfDay(1440)
	repo := archiveRepository{
		activities: []domain.Activity{
			{ID: 42, ProjectName: "\u2028\u2029<&>\"\\\x00\n\u00e4", Hidden: true},
			{ID: 77},
		},
		bookings: []domain.Booking{
			{Day: "2026-12-29", End: &end, ActivityID: 42},
			{Day: "2026-12-30", Start: 1, ActivityID: 77, Comment: "\u2028"},
		},
	}
	expected := `{"version":1,"activities":[{"id":1,"projectName":"\u2028\u2029<&>\"\\\u0000\n` + "\u00e4" + `","activityName":"","projectId":"","activityId":"","hidden":true},{"id":2,"projectName":"","activityName":"","projectId":"","activityId":"","hidden":false}],"bookings":[{"id":1,"bookingday":"2026-12-29","starttime":"00:00","endtime":"24:00","activity":1,"comment":""},{"id":2,"bookingday":"2026-12-30","starttime":"00:01","activity":2,"comment":"\u2028"}]}`
	limits := archiveLimits{archiveSize: maxArchiveSize, jsonSize: len(expected)}
	data, err := encodeArchive(context.Background(), repo, "alice", limits)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := reader.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := entry.Close(); err != nil {
		t.Fatal(err)
	}
	if string(content) != expected {
		t.Fatalf("unexpected JSON: %s", content)
	}
	limits.jsonSize--
	if data, err := encodeArchive(context.Background(), repo, "alice", limits); !errors.Is(err, domain.ErrValidation) || data != nil {
		t.Fatalf("expected size error, got %d bytes and %v", len(data), err)
	}
}

func TestRestoreAtExactArchiveLimits(t *testing.T) {
	for _, boundary := range []string{"json", "zip"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "backup.db")
			store, err := sqlite.Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.(*sqlite.Store).Close() })
			if err := store.WithinTx(ctx, func(repo domain.Repository) error {
				for index := 0; index < 12; index++ {
					activity, err := repo.CreateActivity(ctx, "source", domain.Activity{ProjectName: fmt.Sprintf("project %d", index), Hidden: index%2 == 0})
					if err != nil {
						return err
					}
					for bookingIndex := 0; bookingIndex < 2; bookingIndex++ {
						_, err = repo.CreateBooking(ctx, "source", domain.Booking{Day: "2026-12-29", Start: domain.MinuteOfDay(index % 3), ActivityID: activity.ID, Comment: fmt.Sprintf("booking %d/%d <&\n", index, bookingIndex)})
						if err != nil {
							return err
						}
					}
				}
				activity, err := repo.CreateActivity(ctx, "full", domain.Activity{ActivityName: "to replace"})
				if err != nil {
					return err
				}
				_, err = repo.CreateBooking(ctx, "full", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			service := New(store)
			original, err := service.Export(ctx, "source")
			if err != nil {
				t.Fatal(err)
			}
			reader, err := zip.NewReader(bytes.NewReader(original), int64(len(original)))
			if err != nil {
				t.Fatal(err)
			}
			limits := archiveLimits{archiveSize: maxArchiveSize, jsonSize: maxJSONSize}
			if boundary == "json" {
				limits.jsonSize = int(reader.File[0].UncompressedSize64)
			} else {
				limits.archiveSize = len(original)
			}
			limited := &Service{store: store, limits: limits}
			if _, err := limited.Export(ctx, "source"); err != nil {
				t.Fatalf("export at limit: %v", err)
			}
			tooSmall := limits
			if boundary == "json" {
				tooSmall.jsonSize--
			} else {
				tooSmall.archiveSize--
			}
			if _, err := (&Service{store: store, limits: tooSmall}).Export(ctx, "source"); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("export above limit: %v", err)
			}
			emptyStore, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "empty.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = emptyStore.(*sqlite.Store).Close() })
			emptyService := &Service{store: emptyStore, limits: limits}
			if err := emptyService.Restore(ctx, "empty", original); err != nil {
				t.Fatalf("restore into empty database: %v", err)
			}
			if got, err := emptyService.Export(ctx, "empty"); err != nil || !bytes.Equal(got, original) {
				t.Fatalf("re-export from empty database: same=%v err=%v", bytes.Equal(got, original), err)
			}
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `UPDATE sqlite_sequence SET seq = 9000000000000000000 WHERE name IN ('activities', 'bookings')`); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			for _, user := range []domain.UserID{"empty", "full", "source"} {
				if err := limited.Restore(ctx, user, original); err != nil {
					t.Fatalf("restore %s at %s limit: %v", user, boundary, err)
				}
				got, err := limited.Export(ctx, user)
				if err != nil || !bytes.Equal(got, original) {
					t.Fatalf("re-export %s: same=%v err=%v", user, bytes.Equal(got, original), err)
				}
			}
		})
	}
}

func TestExportRejectsUnrestorableStoredDate(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "backup.db")
	store, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.(*sqlite.Store).Close() })
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		activity, err := repo.CreateActivity(ctx, "alice", domain.Activity{})
		if err != nil {
			return err
		}
		_, err = repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", ActivityID: activity.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE bookings SET day = '2026-02-30'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := New(store).Export(ctx, "alice"); !errors.Is(err, domain.ErrValidation) || data != nil {
		t.Fatalf("expected invalid stored date to prevent export, got %d bytes and %v", len(data), err)
	}
}
