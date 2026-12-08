package tripcommands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/TheJCN/Avito-Course/internal/domain/trip"
	"github.com/TheJCN/Avito-Course/internal/model"
)

type result string

const (
	Created   result = "ok"
	Duplicate result = "duplicate"
)

var (
	ErrInvalidJSON    = errors.New("invalid JSON")
	ErrInvalidCommand = errors.New("invalid create trip command")
	ErrInvalidKey     = errors.New("command key must match driver_id")
)

type txManager interface {
	Do(context.Context, func(context.Context) error) error
}
type inbox interface {
	LockAndCheck(context.Context, uuid.UUID) (bool, error)
	Save(context.Context, uuid.UUID, uuid.UUID) error
}
type tripCreator interface {
	Execute(context.Context, model.CreateTrip) (model.CreateTripResult, error)
}

type Handler struct {
	tx     txManager
	inbox  inbox
	create tripCreator
}

func New(tx txManager, inbox inbox, create tripCreator) *Handler {
	return &Handler{tx: tx, inbox: inbox, create: create}
}

type point struct {
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
}

type command struct {
	ID       uuid.UUID `json:"command_id"`
	UserID   uuid.UUID `json:"user_id"`
	DriverID uuid.UUID `json:"driver_id"`
	Start    point     `json:"start_point"`
	End      point     `json:"end_point"`
	Price    *int64    `json:"price"`
	IssuedAt time.Time `json:"issued_at"`
}

func decode(key, body []byte) (command, error) {
	var c command
	if err := json.Unmarshal(body, &c); err != nil {
		return c, fmt.Errorf("%w: %w", ErrInvalidJSON, err)
	}
	if c.ID == uuid.Nil || c.Start.Latitude == nil || c.Start.Longitude == nil || c.End.Latitude == nil ||
		c.End.Longitude == nil || c.Price == nil || c.IssuedAt.IsZero() {
		return c, ErrInvalidCommand
	}
	driver, err := uuid.ParseBytes(key)
	if err != nil || driver != c.DriverID {
		return c, ErrInvalidKey
	}
	return c, nil
}

func (h *Handler) Handle(ctx context.Context, key, body []byte) (string, error) {
	c, err := decode(key, body)
	if err != nil {
		return "", err
	}
	outcome := Created
	err = h.tx.Do(ctx, func(txCtx context.Context) error {
		duplicate, err := h.inbox.LockAndCheck(txCtx, c.ID)
		if err != nil {
			return err
		}
		if duplicate {
			outcome = Duplicate
			return nil
		}
		created, err := h.create.Execute(txCtx, model.CreateTrip{
			UserID: c.UserID, DriverID: c.DriverID, Price: *c.Price,
			StartLatitude: *c.Start.Latitude, StartLongitude: *c.Start.Longitude,
			EndLatitude: *c.End.Latitude, EndLongitude: *c.End.Longitude,
		})
		if err != nil {
			return err
		}
		return h.inbox.Save(txCtx, c.ID, created.Trip.ID())
	})
	if err != nil {
		return "", err
	}
	return string(outcome), nil
}

// Failure returns bounded, non-sensitive text for the DLQ and logs.
func Failure(err error) (reason, detail string) {
	switch {
	case errors.Is(err, ErrInvalidJSON):
		return "invalid_json", "could not decode command JSON"
	case errors.Is(err, ErrInvalidKey):
		return "invalid_key", "command key must match driver_id"
	case errors.Is(err, ErrInvalidCommand), errors.Is(err, trip.ErrInvalid):
		return "validation", "invalid create trip command fields"
	case errors.Is(err, trip.ErrDriverBusy):
		return "driver_busy", "driver already has an active trip"
	default:
		return "processing_error", "could not process command"
	}
}
