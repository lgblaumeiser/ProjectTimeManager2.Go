package booking_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/booking"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/sqlite"
)

func openStore(t *testing.T) domain.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "booking.db"))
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

func createActivity(t *testing.T, store domain.Store, user domain.UserID) domain.Activity {
	t.Helper()
	var activity domain.Activity
	err := store.WithinTx(context.Background(), func(repo domain.Repository) (err error) {
		activity, err = repo.CreateActivity(context.Background(), user, domain.Activity{ActivityName: "Work"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return activity
}

func minute(value int) *domain.MinuteOfDay {
	result := domain.MinuteOfDay(value)
	return &result
}

type dayQuery struct {
	user domain.UserID
	day  domain.Date
}

type dayQueryStore struct {
	domain.Store
	queries []dayQuery
}

func (store *dayQueryStore) WithinTx(ctx context.Context, fn func(domain.Repository) error) error {
	return store.Store.WithinTx(ctx, func(repo domain.Repository) error {
		return fn(&dayQueryRepository{Repository: repo, store: store})
	})
}

type dayQueryRepository struct {
	domain.Repository
	store *dayQueryStore
}

func (repo *dayQueryRepository) ListAllBookings(context.Context, domain.UserID) ([]domain.Booking, error) {
	return nil, errors.New("unexpected global booking query")
}

func (repo *dayQueryRepository) ListBookingsOnDay(ctx context.Context, user domain.UserID, day domain.Date) ([]domain.Booking, error) {
	repo.store.queries = append(repo.store.queries, dayQuery{user: user, day: day})
	return repo.Repository.ListBookingsOnDay(ctx, user, day)
}

func TestWritesQueryOnlyAffectedUserAndDay(t *testing.T) {
	for _, operation := range []string{"create", "change", "break"} {
		t.Run(operation, func(t *testing.T) {
			ctx := context.Background()
			store := openStore(t)
			alice := createActivity(t, store, "alice")
			bob := createActivity(t, store, "bob")
			otherDay := seedBooking(t, store, "alice", domain.Booking{Day: "9999-12-30", Start: 480, ActivityID: alice.ID, Comment: "other day"})
			foreign := seedBooking(t, store, "bob", domain.Booking{Day: "9999-12-31", Start: 480, ActivityID: bob.ID, Comment: "other user"})
			spy := &dayQueryStore{Store: store}
			service := booking.New(spy)
			switch operation {
			case "create":
				open := seedBooking(t, store, "alice", domain.Booking{Day: "9999-12-31", Start: 540, ActivityID: alice.ID})
				if _, err := service.Create(ctx, "alice", domain.Booking{Day: "9999-12-31", Start: 600, ActivityID: alice.ID}); err != nil {
					t.Fatal(err)
				}
				got, err := service.Get(ctx, "alice", open.ID)
				if err != nil || got.End == nil || *got.End != 600 {
					t.Fatalf("auto-close: %+v, %v", got, err)
				}
			case "change":
				current := seedBooking(t, store, "alice", domain.Booking{Day: "2026-01-01", Start: 600, End: minute(660), ActivityID: alice.ID})
				got, err := service.Change(ctx, "alice", current.ID, domain.BookingPatch{Day: domain.Optional[domain.Date]{Set: true, Value: "9999-12-31"}})
				if err != nil || got.Day != "9999-12-31" {
					t.Fatalf("change day: %+v, %v", got, err)
				}
			case "break":
				current := seedBooking(t, store, "alice", domain.Booking{Day: "9999-12-31", Start: 540, End: minute(660), ActivityID: alice.ID})
				got, err := service.AddBreak(ctx, "alice", domain.Break{Day: "9999-12-31", Start: 600, Length: 30})
				if err != nil || len(got) != 2 || got[0].ID != current.ID || got[0].End == nil || *got[0].End != 600 || got[1].Start != 630 {
					t.Fatalf("split: %+v, %v", got, err)
				}
			}
			if len(spy.queries) != 1 || spy.queries[0] != (dayQuery{user: "alice", day: "9999-12-31"}) {
				t.Fatalf("day queries: %+v", spy.queries)
			}
			for _, fixture := range []struct {
				user    domain.UserID
				booking domain.Booking
			}{{"alice", otherDay}, {"bob", foreign}} {
				got, err := service.Get(ctx, fixture.user, fixture.booking.ID)
				if err != nil || got.End != nil || got.Comment != fixture.booking.Comment {
					t.Fatalf("unrelated booking changed: %+v, %v", got, err)
				}
			}
		})
	}
}

func TestBookingsAutoClose(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := booking.New(store)
	activity := createActivity(t, store, "alice")
	open, err := service.Create(ctx, "alice", domain.Booking{Day: "2026-12-29", Start: 540, ActivityID: activity.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Create(ctx, "alice", domain.Booking{Day: open.Day, Start: 600, ActivityID: -1}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("invalid activity: %v", err)
	}
	got, err := service.Get(ctx, "alice", open.ID)
	if err != nil || got.End != nil {
		t.Fatalf("failed insert must roll back close: %+v, %v", got, err)
	}
	newer, err := service.Create(ctx, "alice", domain.Booking{Day: open.Day, Start: 600, ActivityID: activity.ID})
	if err != nil {
		t.Fatal(err)
	}
	got, err = service.Get(ctx, "alice", open.ID)
	if err != nil || got.End == nil || *got.End != 600 {
		t.Fatalf("previous booking was not closed at 10:00: %+v, %v", got, err)
	}
	if _, err := service.Create(ctx, "alice", domain.Booking{Day: open.Day, Start: 480, End: minute(540), ActivityID: activity.ID}); err != nil {
		t.Fatal(err)
	}
	got, err = service.Get(ctx, "alice", newer.ID)
	if err != nil || got.End != nil {
		t.Fatalf("past completed booking must not close later booking: %+v, %v", got, err)
	}
}

func TestBookingCRUDIsolationAndOverlaps(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := booking.New(store)
	alice := createActivity(t, store, "alice")
	bob := createActivity(t, store, "bob")
	first, err := service.Create(ctx, "alice", domain.Booking{ID: 999, Day: "2026-12-29", Start: 540, End: minute(660), ActivityID: alice.ID, Comment: "work"})
	if err != nil || first.ID == 999 {
		t.Fatalf("create: %+v, %v", first, err)
	}
	second, err := service.Create(ctx, "alice", domain.Booking{Day: first.Day, Start: 600, End: minute(720), ActivityID: alice.ID})
	if err != nil {
		t.Fatalf("overlapping closed booking: %v", err)
	}
	if _, err := service.Create(ctx, "alice", domain.Booking{Day: first.Day, Start: 780, ActivityID: bob.ID}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("foreign activity: %v", err)
	}
	if _, err := service.Get(ctx, "bob", first.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("foreign get: %v", err)
	}
	patch := domain.BookingPatch{Comment: domain.Optional[string]{Set: true}, Start: domain.Optional[domain.MinuteOfDay]{Set: true, Value: 0}}
	if _, err := service.Change(ctx, "bob", first.ID, patch); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("foreign change: %v", err)
	}
	if err := service.Delete(ctx, "bob", first.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("foreign delete: %v", err)
	}
	changed, err := service.Change(ctx, "alice", first.ID, patch)
	if err != nil || changed.Start != 0 || changed.Comment != "" || changed.End == nil || *changed.End != 660 || changed.ActivityID != alice.ID {
		t.Fatalf("partial change: %+v, %v", changed, err)
	}
	changed, err = service.Change(ctx, "alice", first.ID, domain.BookingPatch{End: domain.Optional[*domain.MinuteOfDay]{Set: true}})
	if err != nil || changed.End != nil {
		t.Fatalf("clear end: %+v, %v", changed, err)
	}
	if _, err := service.Change(ctx, "alice", first.ID, domain.BookingPatch{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("empty patch: %v", err)
	}
	if _, err := service.Change(ctx, "alice", second.ID, domain.BookingPatch{ActivityID: domain.Optional[int64]{Set: true, Value: bob.ID}}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("foreign activity in patch: %v", err)
	}
	listed, err := service.List(ctx, "alice", "2026-12-29", "2026-12-30")
	if err != nil || len(listed) != 2 || listed[0].ID != first.ID || listed[1].ID != second.ID {
		t.Fatalf("list: %+v, %v", listed, err)
	}
	listed, err = service.List(ctx, "alice", "2026-12-28", "2026-12-29")
	if err != nil || len(listed) != 0 {
		t.Fatalf("exclusive end: %+v, %v", listed, err)
	}
	if err := service.Delete(ctx, "alice", first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Get(ctx, "alice", first.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get deleted booking: %v", err)
	}
	if err := service.Delete(ctx, "alice", first.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("delete missing booking: %v", err)
	}
}

func seedBooking(t *testing.T, store domain.Store, user domain.UserID, value domain.Booking) domain.Booking {
	t.Helper()
	var created domain.Booking
	err := store.WithinTx(context.Background(), func(repo domain.Repository) (err error) {
		created, err = repo.CreateBooking(context.Background(), user, value)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func TestBreakAcrossBookings(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := booking.New(store)
	alice := createActivity(t, store, "alice")
	bob := createActivity(t, store, "bob")
	first := seedBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 660, End: minute(720), ActivityID: alice.ID, Comment: "first"})
	covered := seedBooking(t, store, "alice", domain.Booking{Day: first.Day, Start: 710, End: minute(730), ActivityID: alice.ID, Comment: "covered"})
	last := seedBooking(t, store, "alice", domain.Booking{Day: first.Day, Start: 720, End: minute(780), ActivityID: alice.ID, Comment: "last"})
	other := seedBooking(t, store, "bob", domain.Booking{Day: first.Day, Start: 660, End: minute(780), ActivityID: bob.ID})
	result, err := service.AddBreak(ctx, "alice", domain.Break{Day: first.Day, Start: 705, Length: 30})
	if err != nil || len(result) != 2 || result[0].ID != first.ID || result[0].End == nil || *result[0].End != 705 || result[0].Comment != "first" || result[1].ID != last.ID || result[1].Start != 735 || result[1].Comment != "last" {
		t.Fatalf("affected bookings: %+v, %v", result, err)
	}
	if _, err := service.Get(ctx, "alice", covered.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("covered booking not deleted: %v", err)
	}
	got, err := service.Get(ctx, "bob", other.ID)
	if err != nil || got.Start != 660 || got.End == nil || *got.End != 780 {
		t.Fatalf("foreign booking changed: %+v, %v", got, err)
	}
}

func TestBreakSplitOpenBookingAndPreserveGap(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := booking.New(store)
	activity := createActivity(t, store, "alice")
	untouched := seedBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 600, End: minute(630), ActivityID: activity.ID})
	open := seedBooking(t, store, "alice", domain.Booking{Day: untouched.Day, Start: 660, ActivityID: activity.ID, Comment: "open"})
	result, err := service.AddBreak(ctx, "alice", domain.Break{Day: open.Day, Start: 705, Length: 30})
	if err != nil || len(result) != 2 || result[0].ID != open.ID || result[0].Start != 660 || result[0].End == nil || *result[0].End != 705 || result[1].ID == open.ID || result[1].Start != 735 || result[1].End != nil || result[1].ActivityID != activity.ID || result[1].Comment != "open" {
		t.Fatalf("split open booking: %+v, %v", result, err)
	}
	got, err := service.Get(ctx, "alice", untouched.ID)
	if err != nil || got.Start != 600 || got.End == nil || *got.End != 630 {
		t.Fatalf("existing gap changed: %+v, %v", got, err)
	}
}

type failWriteStore struct {
	domain.Store
	err error
}

func (store failWriteStore) WithinTx(ctx context.Context, fn func(domain.Repository) error) error {
	return store.Store.WithinTx(ctx, func(repo domain.Repository) error {
		return fn(&failWriteRepository{Repository: repo, err: store.err})
	})
}

type failWriteRepository struct {
	domain.Repository
	err    error
	writes int
}

func (repo *failWriteRepository) UpdateBooking(ctx context.Context, user domain.UserID, value domain.Booking) (domain.Booking, error) {
	repo.writes++
	if repo.writes == 2 {
		return domain.Booking{}, repo.err
	}
	return repo.Repository.UpdateBooking(ctx, user, value)
}

func TestBreakRollback(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	activity := createActivity(t, store, "alice")
	first := seedBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 660, End: minute(720), ActivityID: activity.ID})
	second := seedBooking(t, store, "alice", domain.Booking{Day: first.Day, Start: 720, End: minute(780), ActivityID: activity.ID})
	injected := errors.New("injected write failure")
	service := booking.New(failWriteStore{Store: store, err: injected})
	result, err := service.AddBreak(ctx, "alice", domain.Break{Day: first.Day, Start: 705, Length: 30})
	if !errors.Is(err, injected) || result != nil {
		t.Fatalf("failed break: %+v, %v", result, err)
	}
	service = booking.New(store)
	gotFirst, err := service.Get(ctx, "alice", first.ID)
	if err != nil || gotFirst.Start != 660 || gotFirst.End == nil || *gotFirst.End != 720 {
		t.Fatalf("first booking not rolled back: %+v, %v", gotFirst, err)
	}
	gotSecond, err := service.Get(ctx, "alice", second.ID)
	if err != nil || gotSecond.Start != 720 || gotSecond.End == nil || *gotSecond.End != 780 {
		t.Fatalf("second booking changed: %+v, %v", gotSecond, err)
	}
}

func TestBreakSplitClosedBookingAndExistingGaps(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := booking.New(store)
	activity := createActivity(t, store, "alice")
	first := seedBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 600, End: minute(660), ActivityID: activity.ID, Comment: "first"})
	last := seedBooking(t, store, "alice", domain.Booking{Day: first.Day, Start: 690, End: minute(810), ActivityID: activity.ID, Comment: "last"})
	result, err := service.AddBreak(ctx, "alice", domain.Break{Day: first.Day, Start: 630, Length: 90})
	if err != nil || len(result) != 2 || result[0].ID != first.ID || *result[0].End != 630 || result[1].ID != last.ID || result[1].Start != 720 {
		t.Fatalf("break spanning gap: %+v, %v", result, err)
	}
	result, err = service.AddBreak(ctx, "alice", domain.Break{Day: first.Day, Start: 750, Length: 30})
	if err != nil || len(result) != 2 || result[0].ID != last.ID || result[0].Start != 720 || result[0].End == nil || *result[0].End != 750 || result[1].ID == last.ID || result[1].Start != 780 || result[1].End == nil || *result[1].End != 810 || result[1].Comment != "last" || result[1].ActivityID != activity.ID {
		t.Fatalf("split closed booking: %+v, %v", result, err)
	}
}

func TestUndecidedCasesLeaveBookingsUnchanged(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := booking.New(store)
	activity := createActivity(t, store, "alice")
	open := seedBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 600, ActivityID: activity.ID, Comment: "unchanged"})
	for _, test := range []struct {
		name string
		run  func() error
	}{
		{"no affected booking", func() error {
			_, err := service.AddBreak(ctx, "alice", domain.Break{Day: open.Day, Start: 480, Length: 30})
			return err
		}},
		{"break ends at midnight", func() error {
			_, err := service.AddBreak(ctx, "alice", domain.Break{Day: open.Day, Start: 1380, Length: 60})
			return err
		}},
		{"zero break length", func() error {
			_, err := service.AddBreak(ctx, "alice", domain.Break{Day: open.Day, Start: 620})
			return err
		}},
		{"negative break length", func() error {
			_, err := service.AddBreak(ctx, "alice", domain.Break{Day: open.Day, Start: 620, Length: -1})
			return err
		}},
		{"same start", func() error {
			_, err := service.Create(ctx, "alice", domain.Booking{Day: open.Day, Start: 600, End: minute(660), ActivityID: activity.ID})
			return err
		}},
		{"earlier overlapping start", func() error {
			_, err := service.Create(ctx, "alice", domain.Booking{Day: open.Day, Start: 570, End: minute(630), ActivityID: activity.ID})
			return err
		}},
		{"end equals start", func() error {
			_, err := service.Create(ctx, "alice", domain.Booking{Day: open.Day, Start: 660, End: minute(660), ActivityID: activity.ID})
			return err
		}},
		{"end before start", func() error {
			_, err := service.Change(ctx, "alice", open.ID, domain.BookingPatch{End: domain.Optional[*domain.MinuteOfDay]{Set: true, Value: minute(599)}})
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := test.run(); !errors.Is(err, booking.ErrUndecided) {
				t.Fatalf("expected undecided error, got %v", err)
			}
			got, err := service.Get(ctx, "alice", open.ID)
			if err != nil || got.Start != open.Start || got.End != nil || got.Comment != open.Comment {
				t.Fatalf("booking changed: %+v, %v", got, err)
			}
			all, err := service.List(ctx, "alice", open.Day, "2026-12-30")
			if err != nil || len(all) != 1 {
				t.Fatalf("bookings changed: %+v, %v", all, err)
			}
		})
	}
	if _, err := service.AddBreak(ctx, "alice", domain.Break{Day: open.Day, Start: 1380, Length: 61}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("break crosses midnight: %v", err)
	}
}

func TestMultipleOpenBookingsRemainUndecided(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := booking.New(store)
	activity := createActivity(t, store, "alice")
	first := seedBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 540, ActivityID: activity.ID})
	second := seedBooking(t, store, "alice", domain.Booking{Day: first.Day, Start: 600, ActivityID: activity.ID})
	if _, err := service.Create(ctx, "alice", domain.Booking{Day: first.Day, Start: 660, ActivityID: activity.ID}); !errors.Is(err, booking.ErrUndecided) {
		t.Fatalf("create with multiple open bookings: %v", err)
	}
	if _, err := service.AddBreak(ctx, "alice", domain.Break{Day: first.Day, Start: 630, Length: 30}); !errors.Is(err, booking.ErrUndecided) {
		t.Fatalf("break with multiple open bookings: %v", err)
	}
	for _, id := range []int64{first.ID, second.ID} {
		got, err := service.Get(ctx, "alice", id)
		if err != nil || got.End != nil {
			t.Fatalf("open booking changed: %+v, %v", got, err)
		}
	}
}

func TestChangeIntoUndecidedOverlapIsBlocked(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := booking.New(store)
	activity := createActivity(t, store, "alice")
	earlier := seedBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 480, End: minute(540), ActivityID: activity.ID})
	open := seedBooking(t, store, "alice", domain.Booking{Day: earlier.Day, Start: 600, ActivityID: activity.ID})
	_, err := service.Change(ctx, "alice", earlier.ID, domain.BookingPatch{End: domain.Optional[*domain.MinuteOfDay]{Set: true, Value: minute(630)}})
	if !errors.Is(err, booking.ErrUndecided) {
		t.Fatalf("change into unresolved overlap: %v", err)
	}
	got, err := service.Get(ctx, "alice", earlier.ID)
	if err != nil || got.End == nil || *got.End != 540 {
		t.Fatalf("earlier booking changed: %+v, %v", got, err)
	}
	got, err = service.Get(ctx, "alice", open.ID)
	if err != nil || got.End != nil {
		t.Fatalf("open booking changed: %+v, %v", got, err)
	}
}

func TestChangeDayUsesDestinationOpenBooking(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := booking.New(store)
	activity := createActivity(t, store, "alice")
	original := seedBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 480, End: minute(540), ActivityID: activity.ID})
	sourceOpen := seedBooking(t, store, "alice", domain.Booking{Day: original.Day, Start: 500, ActivityID: activity.ID})
	destinationOpen := seedBooking(t, store, "alice", domain.Booking{Day: "9999-12-31", Start: 510, ActivityID: activity.ID})

	_, err := service.Change(ctx, "alice", sourceOpen.ID, domain.BookingPatch{Day: domain.Optional[domain.Date]{Set: true, Value: "9999-12-31"}})
	if !errors.Is(err, booking.ErrUndecided) {
		t.Fatalf("moving open booking onto another open booking: %v", err)
	}
	got, err := service.Get(ctx, "alice", sourceOpen.ID)
	if err != nil || got.Day != sourceOpen.Day || got.End != nil {
		t.Fatalf("rejected move modified open booking: %+v, %v", got, err)
	}

	_, err = service.Change(ctx, "alice", original.ID, domain.BookingPatch{Day: domain.Optional[domain.Date]{Set: true, Value: "9999-12-31"}})
	if !errors.Is(err, booking.ErrUndecided) {
		t.Fatalf("destination overlap: %v", err)
	}
	got, err = service.Get(ctx, "alice", original.ID)
	if err != nil || got.Day != original.Day || got.End == nil || *got.End != 540 {
		t.Fatalf("rejected change modified booking: %+v, %v", got, err)
	}
	_, err = service.Change(ctx, "alice", original.ID, domain.BookingPatch{
		Day: domain.Optional[domain.Date]{Set: true, Value: "9999-12-31"},
		End: domain.Optional[*domain.MinuteOfDay]{Set: true, Value: minute(510)},
	})
	if err != nil {
		t.Fatalf("booking ending at destination open start: %v", err)
	}
	for _, open := range []domain.Booking{sourceOpen, destinationOpen} {
		got, err := service.Get(ctx, "alice", open.ID)
		if err != nil || got.End != nil {
			t.Fatalf("open booking changed: %+v, %v", got, err)
		}
	}
}

type failCreateStore struct {
	domain.Store
	err error
}

func (store failCreateStore) WithinTx(ctx context.Context, fn func(domain.Repository) error) error {
	return store.Store.WithinTx(ctx, func(repo domain.Repository) error {
		return fn(failCreateRepository{Repository: repo, err: store.err})
	})
}

type failCreateRepository struct {
	domain.Repository
	err error
}

func (repo failCreateRepository) CreateBooking(context.Context, domain.UserID, domain.Booking) (domain.Booking, error) {
	return domain.Booking{}, repo.err
}

func TestBreakSplitRollbackAndCompleteDeletion(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	activity := createActivity(t, store, "alice")
	created := seedBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 600, End: minute(720), ActivityID: activity.ID})
	injected := errors.New("injected split failure")
	service := booking.New(failCreateStore{Store: store, err: injected})
	if result, err := service.AddBreak(ctx, "alice", domain.Break{Day: created.Day, Start: 630, Length: 30}); !errors.Is(err, injected) || result != nil {
		t.Fatalf("failed split: %+v, %v", result, err)
	}
	service = booking.New(store)
	got, err := service.Get(ctx, "alice", created.ID)
	if err != nil || got.Start != 600 || got.End == nil || *got.End != 720 {
		t.Fatalf("split not rolled back: %+v, %v", got, err)
	}
	result, err := service.AddBreak(ctx, "alice", domain.Break{Day: created.Day, Start: 570, Length: 180})
	if err != nil || result == nil || len(result) != 0 {
		t.Fatalf("complete deletion: %+v, %v", result, err)
	}
	if _, err := service.Get(ctx, "alice", created.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("fully covered booking remains: %v", err)
	}
}

func TestConcurrentOverlappingClosedBookings(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := booking.New(store)
	activity := createActivity(t, store, "alice")
	const count = 12
	errs := make(chan error, count)
	var workers sync.WaitGroup
	for index := 0; index < count; index++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			_, err := service.Create(ctx, "alice", domain.Booking{Day: "2026-12-29", Start: 600, End: minute(660), ActivityID: activity.ID})
			errs <- err
		}()
	}
	workers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent create: %v", err)
		}
	}
	got, err := service.List(ctx, "alice", "2026-12-29", "2026-12-30")
	if err != nil || len(got) != count {
		t.Fatalf("concurrent results: %d bookings, %v", len(got), err)
	}
}
