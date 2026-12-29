package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/sqlite"
)

func openStore(t *testing.T, path string) domain.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.(interface{ Close() error }).Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func TestRepositoryUserIsolation(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	var aliceActivity, hiddenActivity, bobActivity domain.Activity
	var aliceBooking, bobBooking domain.Booking
	err := store.WithinTx(ctx, func(repo domain.Repository) (err error) {
		aliceActivity, err = repo.CreateActivity(ctx, "alice", domain.Activity{ProjectName: "Project", ActivityName: "Visible"})
		if err != nil {
			return err
		}
		hiddenActivity, err = repo.CreateActivity(ctx, "alice", domain.Activity{ActivityName: "Hidden", Hidden: true})
		if err != nil {
			return err
		}
		bobActivity, err = repo.CreateActivity(ctx, "bob", domain.Activity{ActivityName: "Bob"})
		if err != nil {
			return err
		}
		end := domain.MinuteOfDay(1440)
		aliceBooking, err = repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", Start: 1439, End: &end, ActivityID: aliceActivity.ID, Comment: "last minute"})
		if err != nil {
			return err
		}
		bobBooking, err = repo.CreateBooking(ctx, "bob", domain.Booking{Day: "2026-12-29", Start: 0, ActivityID: bobActivity.ID})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = store.Read(ctx, func(repo domain.Repository) error {
		visible, err := repo.ListActivities(ctx, "alice", false)
		if err != nil {
			return err
		}
		if len(visible) != 1 || visible[0].ID != aliceActivity.ID {
			t.Fatalf("visible activities: %+v", visible)
		}
		all, err := repo.ListActivities(ctx, "alice", true)
		if err != nil {
			return err
		}
		if len(all) != 2 || all[1].ID != hiddenActivity.ID {
			t.Fatalf("all activities: %+v", all)
		}
		bookings, err := repo.ListBookings(ctx, "alice", "2026-12-29", "2026-12-30")
		if err != nil {
			return err
		}
		if len(bookings) != 1 || bookings[0].ID != aliceBooking.ID || bookings[0].End == nil || *bookings[0].End != 1440 {
			t.Fatalf("bookings: %+v", bookings)
		}
		if _, err = repo.GetActivity(ctx, "alice", bobActivity.ID); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("foreign activity: %v", err)
		}
		if _, err = repo.GetActivity(ctx, "alice", 99999); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("missing activity: %v", err)
		}
		if _, err = repo.GetBooking(ctx, "alice", bobBooking.ID); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("foreign booking: %v", err)
		}
		if _, err = repo.GetBooking(ctx, "alice", 99999); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("missing booking: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = store.WithinTx(ctx, func(repo domain.Repository) error {
		_, err := repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", Start: 0, ActivityID: bobActivity.ID})
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("foreign reference: %v", err)
		}
		_, err = repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", Start: 0, ActivityID: 99999})
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("missing reference: %v", err)
		}
		if err = repo.DeleteActivity(ctx, "alice", bobActivity.ID); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("foreign delete: %v", err)
		}
		if err = repo.DeleteActivity(ctx, "alice", aliceActivity.ID); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("referenced delete: %v", err)
		}
		bobBooking.Comment = "hacked"
		if _, err = repo.UpdateBooking(ctx, "alice", bobBooking); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("foreign update: %v", err)
		}
		if err = repo.DeleteBooking(ctx, "alice", bobBooking.ID); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("foreign booking delete: %v", err)
		}
		aliceBooking.ActivityID = bobActivity.ID
		if _, err = repo.UpdateBooking(ctx, "alice", aliceBooking); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("foreign reference update: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDeleteUserDataRequiresWritableTransactionAndUser(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	if err := store.Read(ctx, func(repo domain.Repository) error {
		if err := repo.DeleteUserData(ctx, "alice"); !errors.Is(err, domain.ErrReadOnly) {
			t.Fatalf("read-only deletion: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		if err := repo.DeleteUserData(ctx, ""); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("empty user deletion: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTechnicalBookingBoundsAndRollback(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	var activity domain.Activity
	if err := store.WithinTx(ctx, func(repo domain.Repository) (err error) {
		activity, err = repo.CreateActivity(ctx, "alice", domain.Activity{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	invalid := []domain.Booking{
		{Day: "2026-02-30", Start: 0, ActivityID: activity.ID},
		{Day: "2026-12-29", Start: -1, ActivityID: activity.ID},
		{Day: "2026-12-29", Start: 1440, ActivityID: activity.ID},
		{Day: "2026-12-29", Start: 0, End: minutePointer(1441), ActivityID: activity.ID},
		{Day: "2026-12-29", Start: 0, End: minutePointer(-1), ActivityID: activity.ID},
	}
	for _, candidate := range invalid {
		err := store.WithinTx(ctx, func(repo domain.Repository) error {
			if _, err := repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", Start: 0, ActivityID: activity.ID}); err != nil {
				return err
			}
			_, err := repo.CreateBooking(ctx, "alice", candidate)
			return err
		})
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("invalid booking %+v: %v", candidate, err)
		}
	}
	if err := store.Read(ctx, func(repo domain.Repository) error {
		bookings, err := repo.ListAllBookings(ctx, "alice")
		if err != nil {
			return err
		}
		if len(bookings) != 0 {
			t.Fatalf("invalid operation left bookings: %+v", bookings)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		_, err := repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", Start: 720, End: minutePointer(720), ActivityID: activity.ID})
		return err
	}); err != nil {
		t.Fatalf("unconfirmed business rule enforced: %v", err)
	}
}

func minutePointer(value domain.MinuteOfDay) *domain.MinuteOfDay { return &value }

func TestListBookingsOnDayUserAndDateBoundsInTransaction(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		alice, err := repo.CreateActivity(ctx, "alice", domain.Activity{})
		if err != nil {
			return err
		}
		bob, err := repo.CreateActivity(ctx, "bob", domain.Activity{})
		if err != nil {
			return err
		}
		var maxDay domain.Booking
		for _, fixture := range []struct {
			user     domain.UserID
			day      domain.Date
			activity int64
			comment  string
		}{
			{"alice", "0001-01-01", alice.ID, "first"},
			{"alice", "9999-12-30", alice.ID, "previous"},
			{"alice", "9999-12-31", alice.ID, "last"},
			{"bob", "9999-12-31", bob.ID, "foreign"},
		} {
			created, err := repo.CreateBooking(ctx, fixture.user, domain.Booking{Day: fixture.day, Start: 480, ActivityID: fixture.activity, Comment: fixture.comment})
			if err != nil {
				return err
			}
			if fixture.comment == "last" {
				maxDay = created
			}
		}
		for _, fixture := range []struct {
			user    domain.UserID
			day     domain.Date
			comment string
		}{
			{"alice", "0001-01-01", "first"},
			{"alice", "9999-12-30", "previous"},
			{"alice", "9999-12-31", "last"},
			{"bob", "9999-12-31", "foreign"},
		} {
			got, err := repo.ListBookingsOnDay(ctx, fixture.user, fixture.day)
			if err != nil || len(got) != 1 || got[0].Comment != fixture.comment {
				t.Fatalf("bookings for %s on %s: %+v, %v", fixture.user, fixture.day, got, err)
			}
		}
		maxDay.Comment = "updated in transaction"
		if _, err := repo.UpdateBooking(ctx, "alice", maxDay); err != nil {
			return err
		}
		got, err := repo.ListBookingsOnDay(ctx, "alice", "9999-12-31")
		if err != nil || len(got) != 1 || got[0].Comment != "updated in transaction" {
			t.Fatalf("transactional day query: %+v, %v", got, err)
		}
		if _, err := repo.ListBookingsOnDay(ctx, "", "9999-12-31"); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("empty user: %v", err)
		}
		if _, err := repo.ListBookingsOnDay(ctx, "alice", "10000-01-01"); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("invalid day: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCRUDAndDateRange(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	var activity domain.Activity
	var booking domain.Booking
	if err := store.WithinTx(ctx, func(repo domain.Repository) (err error) {
		activity, err = repo.CreateActivity(ctx, "alice", domain.Activity{ProjectID: "P1", ActivityID: "A1"})
		if err != nil {
			return err
		}
		activity.ProjectName = "Changed"
		activity.Hidden = true
		activity, err = repo.UpdateActivity(ctx, "alice", activity)
		if err != nil {
			return err
		}
		booking, err = repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", Start: 20, ActivityID: activity.ID})
		if err != nil {
			return err
		}
		booking.Day = "2026-12-30"
		booking.End = minutePointer(1440)
		booking.Comment = "changed"
		booking, err = repo.UpdateBooking(ctx, "alice", booking)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, func(repo domain.Repository) error {
		got, err := repo.GetActivity(ctx, "alice", activity.ID)
		if err != nil {
			return err
		}
		if !got.Hidden || got.ProjectName != "Changed" || got.ProjectID != "P1" || got.ActivityID != "A1" {
			t.Fatalf("activity: %+v", got)
		}
		earlier, err := repo.ListBookings(ctx, "alice", "2026-12-29", "2026-12-30")
		if err != nil {
			return err
		}
		if len(earlier) != 0 {
			t.Fatalf("exclusive end: %+v", earlier)
		}
		later, err := repo.ListBookings(ctx, "alice", "2026-12-30", "2026-12-31")
		if err != nil {
			return err
		}
		if len(later) != 1 || later[0].ID != booking.ID || later[0].Comment != "changed" || later[0].End == nil || *later[0].End != 1440 {
			t.Fatalf("updated bookings: %+v", later)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		if err := repo.DeleteBooking(ctx, "alice", booking.ID); err != nil {
			return err
		}
		return repo.DeleteActivity(ctx, "alice", activity.ID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, func(repo domain.Repository) error {
		if _, err := repo.GetBooking(ctx, "alice", booking.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("deleted booking: %v", err)
		}
		if _, err := repo.GetActivity(ctx, "alice", activity.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("deleted activity: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPanicRollsBack(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	func() {
		defer func() {
			if recover() != "injected panic" {
				t.Fatal("panic not propagated")
			}
		}()
		_ = store.WithinTx(ctx, func(repo domain.Repository) error {
			if _, err := repo.CreateActivity(ctx, "alice", domain.Activity{}); err != nil {
				t.Fatal(err)
			}
			panic("injected panic")
		})
	}()
	if err := store.Read(ctx, func(repo domain.Repository) error {
		activities, err := repo.ListActivities(ctx, "alice", true)
		if err == nil && len(activities) != 0 {
			t.Fatalf("panic left activities: %+v", activities)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestContendedWriteContextDeadline(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	first := openStore(t, path)
	second := openStore(t, path)
	locked := make(chan error, 1)
	release := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- first.WithinTx(ctx, func(repo domain.Repository) error {
			_, err := repo.CreateActivity(ctx, "alice", domain.Activity{})
			locked <- err
			if err != nil {
				return err
			}
			<-release
			return nil
		})
	}()
	if err := <-locked; err != nil {
		close(release)
		<-finished
		t.Fatal(err)
	}
	deadline, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := second.WithinTx(deadline, func(repo domain.Repository) error {
		_, err := repo.CreateActivity(deadline, "bob", domain.Activity{})
		return err
	})
	elapsed := time.Since(started)
	close(release)
	if firstErr := <-finished; firstErr != nil {
		t.Fatal(firstErr)
	}
	if !errors.Is(err, context.DeadlineExceeded) || elapsed > 2*time.Second {
		t.Fatalf("deadline error = %v after %v", err, elapsed)
	}
}

func TestMigrationsReopenAndRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	store := openStore(t, path)
	var activity, replacement domain.Activity
	var booking domain.Booking
	if err := store.WithinTx(ctx, func(repo domain.Repository) (err error) {
		activity, err = repo.CreateActivity(ctx, "alice", domain.Activity{ActivityName: "Original"})
		if err != nil {
			return err
		}
		replacement, err = repo.CreateActivity(ctx, "alice", domain.Activity{ActivityName: "Replacement"})
		if err != nil {
			return err
		}
		end := domain.MinuteOfDay(1440)
		booking, err = repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", Start: 100, End: &end, ActivityID: activity.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected failure")
	err := store.WithinTx(ctx, func(repo domain.Repository) error {
		booking.ActivityID = replacement.ID
		if _, err := repo.UpdateBooking(ctx, "alice", booking); err != nil {
			return err
		}
		if _, err := repo.CreateActivity(ctx, "alice", domain.Activity{ActivityName: "Must rollback"}); err != nil {
			return err
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatalf("rollback error: %v", err)
	}
	if err := store.(interface{ Close() error }).Close(); err != nil {
		t.Fatal(err)
	}
	store = openStore(t, path)
	err = store.Read(ctx, func(repo domain.Repository) error {
		got, err := repo.GetBooking(ctx, "alice", booking.ID)
		if err != nil {
			return err
		}
		if got.ActivityID != activity.ID || got.End == nil || *got.End != 1440 {
			t.Fatalf("persisted booking: %+v", got)
		}
		activities, err := repo.ListActivities(ctx, "alice", true)
		if err != nil {
			return err
		}
		if len(activities) != 2 {
			t.Fatalf("rollback activities: %+v", activities)
		}
		_, err = repo.CreateActivity(ctx, "alice", domain.Activity{})
		if !errors.Is(err, domain.ErrReadOnly) {
			t.Fatalf("write in Read: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
