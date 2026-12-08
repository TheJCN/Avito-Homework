package finish

import (
	"context"

	"github.com/google/uuid"

	"github.com/TheJCN/Avito-Course/internal/domain/trip"
)

type completedPublisher interface {
	PublishCompleted(context.Context, trip.Trip)
}

type PublishingUsecase struct {
	finish  *Usecase
	publish completedPublisher
}

func WithPublisher(finish *Usecase, publisher completedPublisher) *PublishingUsecase {
	return &PublishingUsecase{finish: finish, publish: publisher}
}

func (u *PublishingUsecase) Execute(ctx context.Context, id uuid.UUID) (trip.Trip, error) {
	value, err := u.finish.Execute(ctx, id)
	if err != nil {
		return value, err
	}
	// The database has committed; publication does not change the business result.
	u.publish.PublishCompleted(ctx, value)
	return value, nil
}
