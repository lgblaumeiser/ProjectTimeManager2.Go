package activity_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/activity"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/sqlite"
)

func openStore(t *testing.T) domain.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "activity.db"))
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

func TestActivitiesOwnershipAndDeletion(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := activity.New(store)
	alice, err := service.Create(ctx, "alice", domain.Activity{ProjectName: "Project", ActivityName: "Work", ProjectID: "P1", ActivityID: "A1"})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := service.Create(ctx, "bob", domain.Activity{ActivityName: "Private"})
	if err != nil {
		t.Fatal(err)
	}
	var booking domain.Booking
	if err := store.WithinTx(ctx, func(repo domain.Repository) error {
		var err error
		booking, err = repo.CreateBooking(ctx, "alice", domain.Booking{Day: "2026-12-29", Start: 540, ActivityID: alice.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		user domain.UserID
		want domain.Activity
	}{{"alice", alice}, {"bob", bob}} {
		got, err := service.List(ctx, test.user, false)
		if err != nil || len(got) != 1 || got[0] != test.want {
			t.Fatalf("%s activities: %+v, %v", test.user, got, err)
		}
	}
	if _, err := service.Get(ctx, "bob", alice.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("foreign get: %v", err)
	}
	if _, err := service.Change(ctx, "bob", alice.ID, domain.ActivityPatch{ActivityName: domain.Optional[string]{Set: true, Value: "changed"}}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("foreign change: %v", err)
	}
	if err := service.Delete(ctx, "bob", alice.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("foreign referenced delete leaks reference status: %v", err)
	}
	if err := service.Delete(ctx, "alice", bob.ID); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("foreign unreferenced delete: %v", err)
	}
	if err := service.Delete(ctx, "alice", alice.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("referenced delete: %v", err)
	}
	if err := store.Read(ctx, func(repo domain.Repository) error {
		got, err := repo.GetBooking(ctx, "alice", booking.ID)
		if err == nil && (got.ID != booking.ID || got.ActivityID != alice.ID) {
			t.Fatalf("booking changed after rejected delete: %+v", got)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	hidden, err := service.Change(ctx, "alice", alice.ID, domain.ActivityPatch{Hidden: domain.Optional[bool]{Set: true, Value: true}})
	if err != nil || !hidden.Hidden {
		t.Fatalf("hide referenced activity: %+v, %v", hidden, err)
	}
	visible, err := service.List(ctx, "alice", false)
	if err != nil || len(visible) != 0 {
		t.Fatalf("visible activities: %+v, %v", visible, err)
	}
	all, err := service.List(ctx, "alice", true)
	if err != nil || len(all) != 1 || all[0] != hidden {
		t.Fatalf("all activities: %+v, %v", all, err)
	}
	gotBob, err := service.Get(ctx, "bob", bob.ID)
	if err != nil || gotBob != bob {
		t.Fatalf("other user changed: %+v, %v", gotBob, err)
	}
}

func TestActivityPatchPresenceAndEmptyValues(t *testing.T) {
	ctx := context.Background()
	service := activity.New(openStore(t))
	created, err := service.Create(ctx, "alice", domain.Activity{ID: 999, ProjectName: "Project", ActivityName: "Work", ProjectID: "P1", ActivityID: "A1", Hidden: true})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == 999 || created.Hidden {
		t.Fatalf("new activity must receive its own ID and start visible: %+v", created)
	}
	if _, err := service.Change(ctx, "alice", created.ID, domain.ActivityPatch{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("empty patch: %v", err)
	}
	patch := domain.ActivityPatch{
		ProjectName:  domain.Optional[string]{Set: true},
		ActivityName: domain.Optional[string]{Set: true},
		ProjectID:    domain.Optional[string]{Set: true},
		ActivityID:   domain.Optional[string]{Set: true},
		Hidden:       domain.Optional[bool]{Set: true, Value: true},
	}
	changed, err := service.Change(ctx, "alice", created.ID, patch)
	if err != nil || changed != (domain.Activity{ID: created.ID, Hidden: true}) {
		t.Fatalf("empty values must be applied: %+v, %v", changed, err)
	}
	changed, err = service.Change(ctx, "alice", created.ID, domain.ActivityPatch{ActivityName: domain.Optional[string]{Set: true, Value: "Updated"}})
	if err != nil || changed != (domain.Activity{ID: created.ID, ActivityName: "Updated", Hidden: true}) {
		t.Fatalf("absent fields must be preserved: %+v, %v", changed, err)
	}
	changed, err = service.Change(ctx, "alice", created.ID, domain.ActivityPatch{Hidden: domain.Optional[bool]{Set: true}})
	if err != nil || changed != (domain.Activity{ID: created.ID, ActivityName: "Updated"}) {
		t.Fatalf("explicit false must unhide: %+v, %v", changed, err)
	}
	got, err := service.Get(ctx, "alice", created.ID)
	if err != nil || got != changed {
		t.Fatalf("persisted change: %+v, %v", got, err)
	}
}

func TestActivityMissingAndDelete(t *testing.T) {
	ctx := context.Background()
	service := activity.New(openStore(t))
	created, err := service.Create(ctx, "alice", domain.Activity{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Delete(ctx, "alice", created.ID); err != nil {
		t.Fatalf("delete unreferenced activity: %v", err)
	}
	if _, err := service.Get(ctx, "alice", created.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get deleted activity: %v", err)
	}
	if _, err := service.Change(ctx, "alice", created.ID, domain.ActivityPatch{Hidden: domain.Optional[bool]{Set: true}}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("change deleted activity: %v", err)
	}
	if err := service.Delete(ctx, "alice", created.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("delete missing activity: %v", err)
	}
}

func TestActivityPatchIndividualFields(t *testing.T) {
	ctx := context.Background()
	service := activity.New(openStore(t))
	initial := domain.Activity{ProjectName: "Project", ActivityName: "Work", ProjectID: "P1", ActivityID: "A1"}
	tests := []struct {
		name  string
		patch domain.ActivityPatch
		want  domain.Activity
	}{
		{"project name", domain.ActivityPatch{ProjectName: domain.Optional[string]{Set: true, Value: "New project"}}, domain.Activity{ProjectName: "New project", ActivityName: "Work", ProjectID: "P1", ActivityID: "A1"}},
		{"activity name", domain.ActivityPatch{ActivityName: domain.Optional[string]{Set: true, Value: "New work"}}, domain.Activity{ProjectName: "Project", ActivityName: "New work", ProjectID: "P1", ActivityID: "A1"}},
		{"project id", domain.ActivityPatch{ProjectID: domain.Optional[string]{Set: true, Value: "P2"}}, domain.Activity{ProjectName: "Project", ActivityName: "Work", ProjectID: "P2", ActivityID: "A1"}},
		{"activity id", domain.ActivityPatch{ActivityID: domain.Optional[string]{Set: true, Value: "A2"}}, domain.Activity{ProjectName: "Project", ActivityName: "Work", ProjectID: "P1", ActivityID: "A2"}},
		{"unset value ignored", domain.ActivityPatch{ProjectName: domain.Optional[string]{Value: "ignored"}, Hidden: domain.Optional[bool]{Set: true, Value: true}}, domain.Activity{ProjectName: "Project", ActivityName: "Work", ProjectID: "P1", ActivityID: "A1", Hidden: true}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			created, err := service.Create(ctx, "alice", initial)
			if err != nil {
				t.Fatal(err)
			}
			test.want.ID = created.ID
			got, err := service.Change(ctx, "alice", created.ID, test.patch)
			if err != nil || got != test.want {
				t.Fatalf("change: got %+v, %v; want %+v", got, err, test.want)
			}
			got, err = service.Get(ctx, "alice", created.ID)
			if err != nil || got != test.want {
				t.Fatalf("persisted: got %+v, %v; want %+v", got, err, test.want)
			}
		})
	}
}

func TestActivityInvalidUserAndCanceledContext(t *testing.T) {
	ctx := context.Background()
	service := activity.New(openStore(t))
	patch := domain.ActivityPatch{Hidden: domain.Optional[bool]{Set: true}}
	checks := []struct {
		name string
		run  func(context.Context, domain.UserID) error
	}{
		{"list", func(ctx context.Context, user domain.UserID) error {
			_, err := service.List(ctx, user, false)
			return err
		}},
		{"get", func(ctx context.Context, user domain.UserID) error { _, err := service.Get(ctx, user, 1); return err }},
		{"create", func(ctx context.Context, user domain.UserID) error {
			_, err := service.Create(ctx, user, domain.Activity{})
			return err
		}},
		{"change", func(ctx context.Context, user domain.UserID) error {
			_, err := service.Change(ctx, user, 1, patch)
			return err
		}},
		{"delete", func(ctx context.Context, user domain.UserID) error { return service.Delete(ctx, user, 1) }},
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if err := check.run(ctx, ""); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("empty user: %v", err)
			}
			if err := check.run(canceled, "alice"); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled context: %v", err)
			}
		})
	}
}

type rollbackStore struct {
	domain.Store
	err error
}

func (store rollbackStore) WithinTx(ctx context.Context, fn func(domain.Repository) error) error {
	return store.Store.WithinTx(ctx, func(repo domain.Repository) error {
		if err := fn(repo); err != nil {
			return err
		}
		return store.err
	})
}

func TestActivityWriteRollback(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	service := activity.New(store)
	created, err := service.Create(ctx, "alice", domain.Activity{ActivityName: "Original"})
	if err != nil {
		t.Fatal(err)
	}
	injected := errors.New("transaction failed")
	failing := activity.New(rollbackStore{Store: store, err: injected})
	if got, err := failing.Create(ctx, "alice", domain.Activity{ActivityName: "New"}); !errors.Is(err, injected) || got != (domain.Activity{}) {
		t.Fatalf("failed create: %+v, %v", got, err)
	}
	if got, err := failing.Change(ctx, "alice", created.ID, domain.ActivityPatch{ActivityName: domain.Optional[string]{Set: true, Value: "Changed"}}); !errors.Is(err, injected) || got != (domain.Activity{}) {
		t.Fatalf("failed change: %+v, %v", got, err)
	}
	if err := failing.Delete(ctx, "alice", created.ID); !errors.Is(err, injected) {
		t.Fatalf("failed delete: %v", err)
	}
	all, err := service.List(ctx, "alice", true)
	if err != nil || len(all) != 1 || all[0] != created {
		t.Fatalf("writes must be rolled back: %+v, %v", all, err)
	}
}
