package analysis

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

var ErrUndecided = errors.New("analysis behavior not yet decided")

type Service struct{ store domain.Store }

func New(store domain.Store) *Service { return &Service{store: store} }

func (service *Service) Run(ctx context.Context, user domain.UserID, analyzer string, start, endExclusive domain.Date) ([][]string, error) {
	if _, err := domain.ParseDate(string(start)); err != nil {
		return nil, err
	}
	if _, err := domain.ParseDate(string(endExclusive)); err != nil || endExclusive <= start {
		return nil, domain.ErrValidation
	}
	if analyzer != "hours" && analyzer != "activities" && analyzer != "projects" {
		return nil, domain.ErrValidation
	}
	var bookings []domain.Booking
	var activities []domain.Activity
	err := service.store.Read(ctx, func(repo domain.Repository) error {
		var err error
		bookings, err = repo.ListBookings(ctx, user, start, endExclusive)
		if err != nil {
			return err
		}
		if analyzer != "hours" {
			activities, err = repo.ListActivities(ctx, user, true)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(bookings, func(first, second int) bool {
		if bookings[first].Day != bookings[second].Day {
			return bookings[first].Day < bookings[second].Day
		}
		if bookings[first].Start != bookings[second].Start {
			return bookings[first].Start < bookings[second].Start
		}
		return bookings[first].ID < bookings[second].ID
	})
	previous := -1
	undecided := false
	for index, current := range bookings {
		if current.End != nil && *current.End <= current.Start {
			undecided = true
			continue
		}
		if previous >= 0 {
			earlier := bookings[previous]
			if earlier.Day == current.Day && (earlier.End == nil || *earlier.End > current.Start) {
				return [][]string{{"Error", fmt.Sprintf("%s: Bookings %d and %d overlap.", current.Day, earlier.ID, current.ID)}}, nil
			}
		}
		previous = index
	}
	if len(bookings) == 0 || undecided {
		return nil, ErrUndecided
	}
	if analyzer == "hours" {
		return hours(bookings), nil
	}
	startTime, _ := time.Parse("2006-01-02", string(start))
	return totals(bookings, activities, analyzer, startTime.AddDate(0, 0, 1).Format("2006-01-02") == string(endExclusive))
}

func duration(minutes int) string {
	sign := ""
	if minutes < 0 {
		sign, minutes = "-", -minutes
	}
	return fmt.Sprintf("%s%02d:%02d", sign, minutes/60, minutes%60)
}

func hours(bookings []domain.Booking) [][]string {
	result := [][]string{{"Date", "Start", "End", "Presence", "Work time", "Break", "Total work time", "Total overtime", "Note"}}
	workTotal, overtimeTotal := 0, 0
	for first := 0; first < len(bookings); {
		last := first + 1
		for last < len(bookings) && bookings[last].Day == bookings[first].Day {
			last++
		}
		day := bookings[first:last]
		row := []string{string(day[0].Day), day[0].Start.String(), "", "", "", "", "", "", ""}
		work, open := 0, false
		for _, booking := range day {
			if booking.End == nil {
				open = true
			} else {
				work += int(*booking.End - booking.Start)
			}
		}
		if open {
			row[8] = "Open booking"
		} else {
			end := *day[len(day)-1].End
			presence := int(end - day[0].Start)
			pause := presence - work
			workTotal += work
			date, _ := time.Parse("2006-01-02", string(day[0].Day))
			target := 0
			if date.Weekday() != time.Saturday && date.Weekday() != time.Sunday {
				target = 480
			}
			overtimeTotal += work - target
			row[2], row[3], row[4], row[5] = end.String(), duration(presence), duration(work), duration(pause)
			row[6], row[7] = duration(workTotal), duration(overtimeTotal)
			var warnings []string
			if work > 600 {
				warnings = append(warnings, "Work time exceeds 10 hours")
			}
			if (work > 360 && pause < 30) || (work > 540 && pause < 45) {
				warnings = append(warnings, "Break too short")
			}
			row[8] = strings.Join(warnings, "; ")
		}
		result = append(result, row)
		first = last
	}
	return result
}

type total struct {
	name, id string
	minutes  int
	comments []string
}

func totals(bookings []domain.Booking, activities []domain.Activity, analyzer string, singleDay bool) ([][]string, error) {
	byID := make(map[int64]domain.Activity, len(activities))
	for _, activity := range activities {
		byID[activity.ID] = activity
	}
	groups := make(map[string]*total)
	var keys []string
	allMinutes := 0
	for _, booking := range bookings {
		if booking.End == nil {
			continue
		}
		activity, found := byID[booking.ActivityID]
		if !found {
			return nil, fmt.Errorf("activity %d unavailable", booking.ActivityID)
		}
		key, name, id := fmt.Sprint(activity.ID), activity.ActivityName, activity.ActivityID
		if analyzer == "projects" {
			key, name, id = activity.ProjectID, activity.ProjectName, activity.ProjectID
		}
		group := groups[key]
		if group == nil {
			group = &total{name: name, id: id}
			groups[key] = group
			keys = append(keys, key)
		}
		minutes := int(*booking.End - booking.Start)
		group.minutes += minutes
		allMinutes += minutes
		if singleDay && booking.Comment != "" {
			group.comments = append(group.comments, booking.Comment)
		}
	}
	if allMinutes == 0 {
		return nil, ErrUndecided
	}
	header := []string{"Name", "ID", "Duration", "Share"}
	if singleDay {
		header = append(header, "Comment")
	}
	result := [][]string{header}
	for _, key := range keys {
		group := groups[key]
		row := []string{group.name, group.id, duration(group.minutes), fmt.Sprintf("%.2f%%", float64(group.minutes)*100/float64(allMinutes))}
		if singleDay {
			row = append(row, strings.Join(group.comments, "; "))
		}
		result = append(result, row)
	}
	row := []string{"Total", "", duration(allMinutes), "100.00%"}
	if singleDay {
		row = append(row, "")
	}
	return append(result, row), nil
}
