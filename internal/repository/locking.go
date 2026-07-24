package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/go-boilerplate/internal/model"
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

func lockUserReturning(ctx context.Context, tx *sqlx.Tx, userID string, notFound error) (*model.User, error) {
	user := &model.User{}

	err := tx.GetContext(ctx, user, `
		UPDATE users
		SET id = id
		WHERE id = $1
		RETURNING `+userSelectColumns,
		userID,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, notFound
	case err != nil:
		return nil, fmt.Errorf("lock user and return state: %w", err)
	default:
		return user, nil
	}
}

func lockUserByEmailReturning(ctx context.Context, tx *sqlx.Tx, email string, notFound error) (*model.User, error) {
	user := &model.User{}

	err := tx.GetContext(ctx, user, `
		UPDATE users
		SET id = id
		WHERE email = $1
		RETURNING `+userSelectColumns,
		email,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, notFound
	case err != nil:
		return nil, fmt.Errorf("lock user by email and return state: %w", err)
	default:
		return user, nil
	}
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
