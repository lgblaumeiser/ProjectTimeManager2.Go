package activity

import (
	"context"
	"fmt"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

type Service struct {
	store domain.Store
}

func New(store domain.Store) *Service { return &Service{store: store} }

func (service *Service) List(ctx context.Context, user domain.UserID, includeHidden bool) ([]domain.Activity, error) {
	var activities []domain.Activity
	err := service.store.Read(ctx, func(repo domain.Repository) (err error) {
		activities, err = repo.ListActivities(ctx, user, includeHidden)
		return err
	})
	if err != nil {
		return nil, err
	}
	return activities, nil
}

func (service *Service) Get(ctx context.Context, user domain.UserID, id int64) (domain.Activity, error) {
	var activity domain.Activity
	err := service.store.Read(ctx, func(repo domain.Repository) (err error) {
		activity, err = repo.GetActivity(ctx, user, id)
		return err
	})
	if err != nil {
		return domain.Activity{}, err
	}
	return activity, nil
}

func (service *Service) Create(ctx context.Context, user domain.UserID, data domain.Activity) (domain.Activity, error) {
	data.ID = 0
	data.Hidden = false
	var activity domain.Activity
	err := service.store.WithinTx(ctx, func(repo domain.Repository) (err error) {
		activity, err = repo.CreateActivity(ctx, user, data)
		return err
	})
	if err != nil {
		return domain.Activity{}, err
	}
	return activity, nil
}

func (service *Service) Change(ctx context.Context, user domain.UserID, id int64, patch domain.ActivityPatch) (domain.Activity, error) {
	if !patch.ProjectName.Set && !patch.ActivityName.Set && !patch.ProjectID.Set && !patch.ActivityID.Set && !patch.Hidden.Set {
		return domain.Activity{}, fmt.Errorf("%w: empty activity patch", domain.ErrValidation)
	}
	var activity domain.Activity
	err := service.store.WithinTx(ctx, func(repo domain.Repository) (err error) {
		activity, err = repo.GetActivity(ctx, user, id)
		if err != nil {
			return err
		}
		if patch.ProjectName.Set {
			activity.ProjectName = patch.ProjectName.Value
		}
		if patch.ActivityName.Set {
			activity.ActivityName = patch.ActivityName.Value
		}
		if patch.ProjectID.Set {
			activity.ProjectID = patch.ProjectID.Value
		}
		if patch.ActivityID.Set {
			activity.ActivityID = patch.ActivityID.Value
		}
		if patch.Hidden.Set {
			activity.Hidden = patch.Hidden.Value
		}
		activity, err = repo.UpdateActivity(ctx, user, activity)
		return err
	})
	if err != nil {
		return domain.Activity{}, err
	}
	return activity, nil
}

func (service *Service) Delete(ctx context.Context, user domain.UserID, id int64) error {
	return service.store.WithinTx(ctx, func(repo domain.Repository) error {
		return repo.DeleteActivity(ctx, user, id)
	})
}
