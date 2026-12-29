package booking

import (
	"context"
	"errors"
	"fmt"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

var ErrUndecided = errors.New("booking behavior not yet decided")

type Service struct {
	store domain.Store
}

func New(store domain.Store) *Service { return &Service{store: store} }

func (service *Service) List(ctx context.Context, user domain.UserID, start, endExclusive domain.Date) ([]domain.Booking, error) {
	var bookings []domain.Booking
	err := service.store.Read(ctx, func(repo domain.Repository) (err error) {
		bookings, err = repo.ListBookings(ctx, user, start, endExclusive)
		return err
	})
	if err != nil {
		return nil, err
	}
	return bookings, nil
}

func (service *Service) ListOnDay(ctx context.Context, user domain.UserID, day domain.Date) ([]domain.Booking, error) {
	var bookings []domain.Booking
	err := service.store.Read(ctx, func(repo domain.Repository) (err error) {
		bookings, err = repo.ListBookingsOnDay(ctx, user, day)
		return err
	})
	if err != nil {
		return nil, err
	}
	return bookings, nil
}

func (service *Service) Get(ctx context.Context, user domain.UserID, id int64) (domain.Booking, error) {
	var booking domain.Booking
	err := service.store.Read(ctx, func(repo domain.Repository) (err error) {
		booking, err = repo.GetBooking(ctx, user, id)
		return err
	})
	if err != nil {
		return domain.Booking{}, err
	}
	return booking, nil
}

func (service *Service) Create(ctx context.Context, user domain.UserID, data domain.Booking) (domain.Booking, error) {
	if err := validateBooking(data); err != nil {
		return domain.Booking{}, err
	}
	data.ID = 0
	var created domain.Booking
	err := service.store.WithinTx(ctx, func(repo domain.Repository) error {
		bookings, err := repo.ListBookingsOnDay(ctx, user, data.Day)
		if err != nil {
			return err
		}
		var open *domain.Booking
		for _, existing := range bookings {
			if existing.Day != data.Day || existing.End != nil {
				continue
			}
			if open != nil {
				return fmt.Errorf("%w: multiple open bookings", ErrUndecided)
			}
			current := existing
			open = &current
		}
		if open != nil {
			if data.Start > open.Start {
				end := data.Start
				open.End = &end
				if _, err := repo.UpdateBooking(ctx, user, *open); err != nil {
					return err
				}
			} else if data.End == nil || *data.End > open.Start {
				return fmt.Errorf("%w: booking overlaps an open booking at or before its start", ErrUndecided)
			}
		}
		created, err = repo.CreateBooking(ctx, user, data)
		return err
	})
	if err != nil {
		return domain.Booking{}, err
	}
	return created, nil
}

func (service *Service) Change(ctx context.Context, user domain.UserID, id int64, patch domain.BookingPatch) (domain.Booking, error) {
	if !patch.Day.Set && !patch.Start.Set && !patch.End.Set && !patch.ActivityID.Set && !patch.Comment.Set {
		return domain.Booking{}, fmt.Errorf("%w: empty booking patch", domain.ErrValidation)
	}
	var changed domain.Booking
	err := service.store.WithinTx(ctx, func(repo domain.Repository) error {
		current, err := repo.GetBooking(ctx, user, id)
		if err != nil {
			return err
		}
		if patch.Day.Set {
			current.Day = patch.Day.Value
		}
		if patch.Start.Set {
			current.Start = patch.Start.Value
		}
		if patch.End.Set {
			current.End = patch.End.Value
		}
		if patch.ActivityID.Set {
			current.ActivityID = patch.ActivityID.Value
		}
		if patch.Comment.Set {
			current.Comment = patch.Comment.Value
		}
		if err := validateBooking(current); err != nil {
			return err
		}
		bookings, err := repo.ListBookingsOnDay(ctx, user, current.Day)
		if err != nil {
			return err
		}
		for _, existing := range bookings {
			if existing.ID == id || existing.Day != current.Day || existing.End != nil {
				continue
			}
			if current.End == nil {
				return fmt.Errorf("%w: multiple open bookings", ErrUndecided)
			}
			if current.Start <= existing.Start && *current.End > existing.Start {
				return fmt.Errorf("%w: booking overlaps an open booking at or before its start", ErrUndecided)
			}
		}
		changed, err = repo.UpdateBooking(ctx, user, current)
		return err
	})
	if err != nil {
		return domain.Booking{}, err
	}
	return changed, nil
}

func (service *Service) Delete(ctx context.Context, user domain.UserID, id int64) error {
	return service.store.WithinTx(ctx, func(repo domain.Repository) error {
		return repo.DeleteBooking(ctx, user, id)
	})
}

func (service *Service) AddBreak(ctx context.Context, user domain.UserID, pause domain.Break) ([]domain.Booking, error) {
	if _, err := domain.ParseDate(string(pause.Day)); err != nil {
		return nil, err
	}
	if !pause.Start.ValidStart() {
		return nil, fmt.Errorf("%w: invalid break start", domain.ErrValidation)
	}
	if pause.Length <= 0 {
		return nil, fmt.Errorf("%w: non-positive break length", ErrUndecided)
	}
	remaining := 1440 - int(pause.Start)
	if pause.Length > remaining {
		return nil, fmt.Errorf("%w: break crosses midnight", domain.ErrValidation)
	}
	if pause.Length == remaining {
		return nil, fmt.Errorf("%w: break ends at midnight", ErrUndecided)
	}
	end := pause.Start + domain.MinuteOfDay(pause.Length)
	var result []domain.Booking
	err := service.store.WithinTx(ctx, func(repo domain.Repository) error {
		bookings, err := repo.ListBookingsOnDay(ctx, user, pause.Day)
		if err != nil {
			return err
		}
		openCount := 0
		for _, current := range bookings {
			if current.Day != pause.Day {
				continue
			}
			if err := validateBooking(current); err != nil {
				return err
			}
			if current.End == nil {
				openCount++
			}
		}
		if openCount > 1 {
			return fmt.Errorf("%w: multiple open bookings", ErrUndecided)
		}
		affected := false
		for _, current := range bookings {
			if current.Day != pause.Day || current.Start >= end || (current.End != nil && *current.End <= pause.Start) {
				continue
			}
			affected = true
			left := current.Start < pause.Start
			right := current.End == nil || *current.End > end
			switch {
			case left && right:
				second := current
				second.ID = 0
				second.Start = end
				current.End = &pause.Start
				first, err := repo.UpdateBooking(ctx, user, current)
				if err != nil {
					return err
				}
				second, err = repo.CreateBooking(ctx, user, second)
				if err != nil {
					return err
				}
				result = append(result, first, second)
			case left:
				current.End = &pause.Start
				changed, err := repo.UpdateBooking(ctx, user, current)
				if err != nil {
					return err
				}
				result = append(result, changed)
			case right:
				current.Start = end
				changed, err := repo.UpdateBooking(ctx, user, current)
				if err != nil {
					return err
				}
				result = append(result, changed)
			default:
				if err := repo.DeleteBooking(ctx, user, current.ID); err != nil {
					return err
				}
			}
		}
		if !affected {
			return fmt.Errorf("%w: break affects no booking", ErrUndecided)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if result == nil {
		result = []domain.Booking{}
	}
	return result, nil
}

func validateBooking(booking domain.Booking) error {
	if _, err := domain.ParseDate(string(booking.Day)); err != nil {
		return err
	}
	if !booking.Start.ValidStart() || (booking.End != nil && !booking.End.ValidEnd()) {
		return fmt.Errorf("%w: invalid time", domain.ErrValidation)
	}
	if booking.End != nil && *booking.End <= booking.Start {
		return fmt.Errorf("%w: booking end at or before start", ErrUndecided)
	}
	return nil
}
