package analysis_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/analysis"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/sqlite"
)

func openStore(t *testing.T) domain.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "analysis.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.(interface{ Close() error }).Close() })
	return store
}

func seed(t *testing.T, store domain.Store, user domain.UserID, day domain.Date, start, end int) domain.Booking {
	t.Helper()
	var result domain.Booking
	err := store.WithinTx(context.Background(), func(repo domain.Repository) error {
		activity, err := repo.CreateActivity(context.Background(), user, domain.Activity{ProjectName: "Project", ProjectID: "P", ActivityName: "Work", ActivityID: "A"})
		if err != nil {
			return err
		}
		endMinute := domain.MinuteOfDay(end)
		result, err = repo.CreateBooking(context.Background(), user, domain.Booking{Day: day, Start: domain.MinuteOfDay(start), End: &endMinute, ActivityID: activity.ID})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestAnalysisOverlapInsideAndOutsidePeriod(t *testing.T) {
	store := openStore(t)
	seed(t, store, "alice", "2026-12-28", 480, 540)
	first := seed(t, store, "alice", "2026-12-29", 480, 600)
	second := seed(t, store, "alice", "2026-12-29", 540, 660)
	seed(t, store, "bob", "2026-12-28", 480, 600)
	seed(t, store, "bob", "2026-12-28", 540, 660)
	want := [][]string{{"Error", fmt.Sprintf("2026-12-29: Bookings %d and %d overlap.", first.ID, second.ID)}}
	for _, analyzer := range []string{"hours", "activities", "projects"} {
		t.Run(analyzer, func(t *testing.T) {
			service := analysis.New(store)
			got, err := service.Run(context.Background(), "alice", analyzer, "2026-12-28", "2026-12-30")
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("inside: got %v, %v; want %v", got, err, want)
			}
			got, err = service.Run(context.Background(), "alice", analyzer, "2026-12-28", "2026-12-29")
			if err != nil || len(got) == 0 || got[0][0] == "Error" {
				t.Fatalf("outside or foreign overlap affected analysis: %v, %v", got, err)
			}
		})
	}
}

func fixtureActivity(t *testing.T, store domain.Store, user domain.UserID, activity domain.Activity) domain.Activity {
	t.Helper()
	err := store.WithinTx(context.Background(), func(repo domain.Repository) (err error) {
		activity, err = repo.CreateActivity(context.Background(), user, activity)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return activity
}

func fixtureBooking(t *testing.T, store domain.Store, user domain.UserID, booking domain.Booking) domain.Booking {
	t.Helper()
	err := store.WithinTx(context.Background(), func(repo domain.Repository) (err error) {
		booking, err = repo.CreateBooking(context.Background(), user, booking)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return booking
}

func endAt(minutes int) *domain.MinuteOfDay {
	value := domain.MinuteOfDay(minutes)
	return &value
}

func TestHoursDailyAndCumulative(t *testing.T) {
	store := openStore(t)
	activity := fixtureActivity(t, store, "alice", domain.Activity{ActivityName: "Work"})
	for _, booking := range []domain.Booking{
		{Day: "2026-12-25", Start: 480, End: endAt(720)},
		{Day: "2026-12-25", Start: 750, End: endAt(1020)},
		{Day: "2026-12-26", Start: 1380, End: endAt(1440)},
		{Day: "2026-12-27", Start: 360, End: endAt(420)},
		{Day: "2026-12-27", Start: 480},
		{Day: "2026-12-28", Start: 480, End: endAt(1095)},
	} {
		booking.ActivityID = activity.ID
		fixtureBooking(t, store, "alice", booking)
	}
	want := [][]string{
		{"Date", "Start", "End", "Presence", "Work time", "Break", "Total work time", "Total overtime", "Note"},
		{"2026-12-25", "08:00", "17:00", "09:00", "08:30", "00:30", "08:30", "00:30", ""},
		{"2026-12-26", "23:00", "24:00", "01:00", "01:00", "00:00", "09:30", "01:30", ""},
		{"2026-12-27", "06:00", "", "", "", "", "", "", "Open booking"},
		{"2026-12-28", "08:00", "18:15", "10:15", "10:15", "00:00", "19:45", "03:45", "Work time exceeds 10 hours; Break too short"},
	}
	got, err := analysis.New(store).Run(context.Background(), "alice", "hours", "2026-12-25", "2026-12-29")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, %v; want %#v", got, err, want)
	}
}

func TestHoursBreakWarningThresholds(t *testing.T) {
	for _, test := range []struct {
		name        string
		work, pause int
		wantWarning bool
	}{
		{"six hours", 360, 0, false},
		{"over six insufficient", 361, 29, true},
		{"over six sufficient", 361, 30, false},
		{"nine hours sufficient", 540, 30, false},
		{"over nine insufficient", 541, 44, true},
		{"over nine sufficient", 541, 45, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := openStore(t)
			activity := fixtureActivity(t, store, "alice", domain.Activity{ActivityName: "Work"})
			fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 480, End: endAt(540), ActivityID: activity.ID})
			fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: domain.MinuteOfDay(540 + test.pause), End: endAt(540 + test.pause + test.work - 60), ActivityID: activity.ID})
			got, err := analysis.New(store).Run(context.Background(), "alice", "hours", "2026-12-29", "2026-12-30")
			if err != nil || len(got) != 2 || (got[1][8] == "Break too short") != test.wantWarning {
				t.Fatalf("got %v, %v; warning wanted %v", got, err, test.wantWarning)
			}
		})
	}
}

func TestHoursTenHourWarningThreshold(t *testing.T) {
	for _, test := range []struct {
		work int
		want string
	}{{600, ""}, {601, "Work time exceeds 10 hours"}} {
		t.Run(fmt.Sprint(test.work), func(t *testing.T) {
			store := openStore(t)
			activity := fixtureActivity(t, store, "alice", domain.Activity{ActivityName: "Work"})
			fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 480, End: endAt(780), ActivityID: activity.ID})
			fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 825, End: endAt(825 + test.work - 300), ActivityID: activity.ID})
			got, err := analysis.New(store).Run(context.Background(), "alice", "hours", "2026-12-29", "2026-12-30")
			if err != nil || len(got) != 2 || got[1][8] != test.want {
				t.Fatalf("got %v, %v; want warning %q", got, err, test.want)
			}
		})
	}
}

func TestHoursSundayHasZeroTarget(t *testing.T) {
	store := openStore(t)
	activity := fixtureActivity(t, store, "alice", domain.Activity{ActivityName: "Work"})
	fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-27", Start: 480, End: endAt(540), ActivityID: activity.ID})
	got, err := analysis.New(store).Run(context.Background(), "alice", "hours", "2026-12-27", "2026-12-28")
	if err != nil || len(got) != 2 || got[1][6] != "01:00" || got[1][7] != "01:00" {
		t.Fatalf("Sunday target: %v, %v", got, err)
	}
}

func TestActivityAndProjectTotals(t *testing.T) {
	store := openStore(t)
	first := fixtureActivity(t, store, "alice", domain.Activity{ProjectName: "Project One", ProjectID: "P1", ActivityName: "Design", ActivityID: "A", Hidden: true})
	second := fixtureActivity(t, store, "alice", domain.Activity{ProjectName: "Project One", ProjectID: "P1", ActivityName: "Build", ActivityID: "B"})
	third := fixtureActivity(t, store, "alice", domain.Activity{ProjectName: "Project Two", ProjectID: "P2", ActivityName: "Test", ActivityID: "C"})
	for _, booking := range []domain.Booking{
		{Day: "2026-12-29", Start: 480, End: endAt(540), ActivityID: first.ID, Comment: "sketch"},
		{Day: "2026-12-29", Start: 540, End: endAt(570), ActivityID: second.ID, Comment: "code"},
		{Day: "2026-12-29", Start: 570, End: endAt(600), ActivityID: third.ID, Comment: "check"},
		{Day: "2026-12-29", Start: 600, ActivityID: third.ID, Comment: "unfinished"},
	} {
		fixtureBooking(t, store, "alice", booking)
	}
	service := analysis.New(store)
	for _, test := range []struct {
		analyzer string
		want     [][]string
	}{
		{"activities", [][]string{{"Name", "ID", "Duration", "Share", "Comment"}, {"Design", "A", "01:00", "50.00%", "sketch"}, {"Build", "B", "00:30", "25.00%", "code"}, {"Test", "C", "00:30", "25.00%", "check"}, {"Total", "", "02:00", "100.00%", ""}}},
		{"projects", [][]string{{"Name", "ID", "Duration", "Share", "Comment"}, {"Project One", "P1", "01:30", "75.00%", "sketch; code"}, {"Project Two", "P2", "00:30", "25.00%", "check"}, {"Total", "", "02:00", "100.00%", ""}}},
	} {
		t.Run(test.analyzer, func(t *testing.T) {
			got, err := service.Run(context.Background(), "alice", test.analyzer, "2026-12-29", "2026-12-30")
			if err != nil || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %#v, %v; want %#v", got, err, test.want)
			}
			got, err = service.Run(context.Background(), "alice", test.analyzer, "2026-12-29", "2026-12-31")
			if err != nil || len(got[0]) != 4 {
				t.Fatalf("multi-day comments: %v, %v", got, err)
			}
		})
	}
}

func TestAnalysisTotalsForSameActivityAcrossDays(t *testing.T) {
	store := openStore(t)
	first := fixtureActivity(t, store, "alice", domain.Activity{ProjectName: "Project One", ProjectID: "P1", ActivityName: "Design", ActivityID: "A"})
	second := fixtureActivity(t, store, "alice", domain.Activity{ProjectName: "Project Two", ProjectID: "P2", ActivityName: "Build", ActivityID: "B"})
	for _, booking := range []domain.Booking{
		{Day: "2026-12-28", Start: 480, End: endAt(540), ActivityID: first.ID},
		{Day: "2026-12-28", Start: 570, End: endAt(660), ActivityID: first.ID},
		{Day: "2026-12-28", Start: 660, End: endAt(690), ActivityID: second.ID},
		{Day: "2026-12-29", Start: 480, End: endAt(525), ActivityID: first.ID},
		{Day: "2026-12-29", Start: 540, End: endAt(615), ActivityID: first.ID},
	} {
		fixtureBooking(t, store, "alice", booking)
	}
	service := analysis.New(store)
	for _, test := range []struct {
		analyzer string
		want     [][]string
	}{
		{"hours", [][]string{
			{"Date", "Start", "End", "Presence", "Work time", "Break", "Total work time", "Total overtime", "Note"},
			{"2026-12-28", "08:00", "11:30", "03:30", "03:00", "00:30", "03:00", "-05:00", ""},
			{"2026-12-29", "08:00", "10:15", "02:15", "02:00", "00:15", "05:00", "-11:00", ""},
		}},
		{"activities", [][]string{{"Name", "ID", "Duration", "Share"}, {"Design", "A", "04:30", "90.00%"}, {"Build", "B", "00:30", "10.00%"}, {"Total", "", "05:00", "100.00%"}}},
		{"projects", [][]string{{"Name", "ID", "Duration", "Share"}, {"Project One", "P1", "04:30", "90.00%"}, {"Project Two", "P2", "00:30", "10.00%"}, {"Total", "", "05:00", "100.00%"}}},
	} {
		t.Run(test.analyzer, func(t *testing.T) {
			got, err := service.Run(context.Background(), "alice", test.analyzer, "2026-12-28", "2026-12-30")
			if err != nil || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %#v, %v; want %#v", got, err, test.want)
			}
		})
	}
}

func TestAnalysisEarlierOpenBookingOverlapsLaterBooking(t *testing.T) {
	store := openStore(t)
	activity := fixtureActivity(t, store, "alice", domain.Activity{ActivityName: "Work"})
	later := fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 600, End: endAt(660), ActivityID: activity.ID})
	open := fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 570, ActivityID: activity.ID})
	want := [][]string{{"Error", fmt.Sprintf("2026-12-29: Bookings %d and %d overlap.", open.ID, later.ID)}}
	for _, analyzer := range []string{"hours", "activities", "projects"} {
		t.Run(analyzer, func(t *testing.T) {
			got, err := analysis.New(store).Run(context.Background(), "alice", analyzer, "2026-12-29", "2026-12-30")
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, %v; want %v", got, err, want)
			}
		})
	}
}

func TestAnalysisOpenOverlapAndUndecided(t *testing.T) {
	store := openStore(t)
	activity := fixtureActivity(t, store, "alice", domain.Activity{ActivityName: "Work"})
	open := fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 600, ActivityID: activity.ID})
	service := analysis.New(store)
	for _, analyzer := range []string{"activities", "projects"} {
		if _, err := service.Run(context.Background(), "alice", analyzer, "2026-12-29", "2026-12-30"); !errors.Is(err, analysis.ErrUndecided) {
			t.Fatalf("%s open only: %v", analyzer, err)
		}
	}
	other := fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 570, End: endAt(610), ActivityID: activity.ID})
	for _, analyzer := range []string{"hours", "activities", "projects"} {
		got, err := service.Run(context.Background(), "alice", analyzer, "2026-12-29", "2026-12-30")
		want := [][]string{{"Error", fmt.Sprintf("2026-12-29: Bookings %d and %d overlap.", other.ID, open.ID)}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %v, %v; want %v", analyzer, got, err, want)
		}
	}
	for _, dates := range [][2]domain.Date{{"2026-12-28", "2026-12-29"}, {"2026-12-30", "2026-12-31"}} {
		if _, err := service.Run(context.Background(), "alice", "hours", dates[0], dates[1]); !errors.Is(err, analysis.ErrUndecided) {
			t.Fatalf("empty: %v", err)
		}
	}
	for _, dates := range [][2]domain.Date{{"bad", "2026-12-30"}, {"2026-12-29", "bad"}, {"2026-12-29", "2026-12-29"}, {"2026-12-30", "2026-12-29"}} {
		if _, err := service.Run(context.Background(), "alice", "hours", dates[0], dates[1]); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("invalid range %v: %v", dates, err)
		}
	}
}

func TestAnalysisUnconfirmedTimeOrder(t *testing.T) {
	for _, end := range []int{600, 540} {
		t.Run(fmt.Sprint(end), func(t *testing.T) {
			store := openStore(t)
			activity := fixtureActivity(t, store, "alice", domain.Activity{ActivityName: "Work"})
			fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 600, End: endAt(end), ActivityID: activity.ID})
			for _, analyzer := range []string{"hours", "activities", "projects"} {
				got, err := analysis.New(store).Run(context.Background(), "alice", analyzer, "2026-12-29", "2026-12-30")
				if !errors.Is(err, analysis.ErrUndecided) || got != nil {
					t.Fatalf("%s: got %v, %v; want undecided", analyzer, got, err)
				}
			}
		})
	}
	store := openStore(t)
	activity := fixtureActivity(t, store, "alice", domain.Activity{ActivityName: "Work"})
	first := fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 480, End: endAt(720), ActivityID: activity.ID})
	fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 540, End: endAt(540), ActivityID: activity.ID})
	second := fixtureBooking(t, store, "alice", domain.Booking{Day: "2026-12-29", Start: 600, End: endAt(660), ActivityID: activity.ID})
	want := [][]string{{"Error", fmt.Sprintf("2026-12-29: Bookings %d and %d overlap.", first.ID, second.ID)}}
	for _, analyzer := range []string{"hours", "activities", "projects"} {
		got, err := analysis.New(store).Run(context.Background(), "alice", analyzer, "2026-12-29", "2026-12-30")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %v, %v; want %v", analyzer, got, err, want)
		}
	}
}
