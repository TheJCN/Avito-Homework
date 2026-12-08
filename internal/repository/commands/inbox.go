package commands

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/TheJCN/Avito-Course/internal/infra/postgres/transaction"
)

// Inbox is only used inside the transaction that creates the trip.
type Inbox struct{}

func (Inbox) LockAndCheck(ctx context.Context, id uuid.UUID) (bool, error) {
	tx := transaction.FromContext(ctx)
	if tx == nil {
		return false, errors.New("command inbox requires transaction")
	}
	// Serialize identical command IDs. A hash collision only serializes unrelated commands.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", id.String()); err != nil {
		return false, fmt.Errorf("lock command: %w", err)
	}
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM processed_commands WHERE command_id = $1)", id).Scan(&exists); err != nil {
		return false, fmt.Errorf("check processed command: %w", err)
	}
	return exists, nil
}

func (Inbox) Save(ctx context.Context, commandID, tripID uuid.UUID) error {
	tx := transaction.FromContext(ctx)
	if tx == nil {
		return errors.New("command inbox requires transaction")
	}
	if _, err := tx.Exec(ctx, "INSERT INTO processed_commands (command_id, trip_id) VALUES ($1, $2)", commandID, tripID); err != nil {
		return fmt.Errorf("save processed command: %w", err)
	}
	return nil
}
