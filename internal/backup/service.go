package backup

import (
	"context"
	"fmt"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

type Service struct {
	store  domain.Store
	limits archiveLimits
}

var backupOperations = make(chan struct{}, 1)

func acquireBackup(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case backupOperations <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-backupOperations
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func New(store domain.Store) *Service {
	return &Service{store: store, limits: archiveLimits{archiveSize: maxArchiveSize, jsonSize: maxJSONSize}}
}

func (service *Service) Export(ctx context.Context, user domain.UserID) ([]byte, error) {
	if err := acquireBackup(ctx); err != nil {
		return nil, err
	}
	defer func() { <-backupOperations }()
	var archive []byte
	if err := service.store.Read(ctx, func(repo domain.Repository) (err error) {
		archive, err = encodeArchive(ctx, repo, user, service.limits)
		return err
	}); err != nil {
		return nil, err
	}
	return archive, nil
}

func (service *Service) Restore(ctx context.Context, user domain.UserID, archive []byte) error {
	if err := acquireBackup(ctx); err != nil {
		return err
	}
	defer func() { <-backupOperations }()
	activities, bookings, err := decodeArchive(ctx, archive, service.limits)
	if err != nil {
		return err
	}
	if _, err := encodeArchive(ctx, archiveRepository{activities: activities, bookings: bookings}, user, service.limits); err != nil {
		return err
	}
	return service.store.WithinTx(ctx, func(repo domain.Repository) error {
		if err := repo.DeleteUserData(ctx, user); err != nil {
			return err
		}
		ids := make(map[int64]int64, len(activities))
		for _, activity := range activities {
			archiveID := activity.ID
			activity.ID = 0
			created, err := repo.CreateActivity(ctx, user, activity)
			if err != nil {
				return err
			}
			ids[archiveID] = created.ID
		}
		for _, booking := range bookings {
			booking.ID = 0
			booking.ActivityID = ids[booking.ActivityID]
			if _, err := repo.CreateBooking(ctx, user, booking); err != nil {
				return err
			}
		}
		_, err := encodeArchive(ctx, repo, user, service.limits)
		return err
	})
}

type archiveRepository struct {
	activities []domain.Activity
	bookings   []domain.Booking
}

func (repo archiveRepository) WalkActivities(ctx context.Context, user domain.UserID, maxFieldBytes int, visit func(domain.Activity) error) error {
	for _, activity := range repo.activities {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := visit(activity); err != nil {
			return err
		}
	}
	return nil
}

func (repo archiveRepository) WalkBookings(ctx context.Context, user domain.UserID, maxFieldBytes int, visit func(domain.Booking) error) error {
	for _, booking := range repo.bookings {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := visit(booking); err != nil {
			return err
		}
	}
	return nil
}

func invalidArchive(reason string) error {
	return fmt.Errorf("%w: invalid backup: %s", domain.ErrValidation, reason)
}
