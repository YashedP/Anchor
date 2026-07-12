package repository

import (
	"context"
	"fmt"

	"github.com/jmoiron/sqlx"
)

func lockUser(ctx context.Context, tx *sqlx.Tx, userID string, notFound error) error {
	result, err := tx.ExecContext(ctx, `UPDATE users SET id = id WHERE id = $1`, userID)
	if err != nil {
		return fmt.Errorf("lock user: %w", err)
	}

	if err := requireAffectedRows(result, notFound); err != nil {
		return err
	}

	return nil
}

func lockSubscriptionOwner(ctx context.Context, tx *sqlx.Tx, subscriptionID string) error {
	result, err := tx.ExecContext(ctx, `
		UPDATE users
		SET id = id
		WHERE id = (SELECT user_id FROM subscriptions WHERE id = $1)
	`, subscriptionID)
	if err != nil {
		return fmt.Errorf("lock subscription owner: %w", err)
	}

	if err := requireAffectedRows(result, ErrSubscriptionNotFound); err != nil {
		return err
	}

	return nil
}
