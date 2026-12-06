package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jmoiron/sqlx"

	"github.com/YashedP/Anchor/internal/model"
)

// AccountProvisioning inserts the product rows every new account has, an
// empty profile, inside the identity transaction that inserts the user.
type AccountProvisioning struct {
	Profile *model.Profile
}

func (p *AccountProvisioning) RunInTx(ctx context.Context, tx *sqlx.Tx) error {
	profile := p.Profile
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO profiles (id, user_id, name, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5)
	`, profile.ID, profile.UserID, profile.Name, profile.CreatedAt, profile.UpdatedAt); err != nil {
		return fmt.Errorf("create account profile: %w", err)
	}

	return nil
}

// EmailChangeDisplayName loads the greeting name for email-change messages
// inside the identity transaction that records the request. DisplayName is
// the profile name, or "User" when it is blank or missing.
type EmailChangeDisplayName struct {
	UserID      string
	DisplayName string
}

func (d *EmailChangeDisplayName) RunInTx(ctx context.Context, tx *sqlx.Tx) error {
	d.DisplayName = "User"

	var profileName string

	err := tx.GetContext(ctx, &profileName, `SELECT name FROM profiles WHERE user_id = $1`, d.UserID)
	switch {
	case err == nil && profileName != "":
		d.DisplayName = profileName
	case err == nil:
		// Keep the generic fallback for blank profile names.
	case errors.Is(err, sql.ErrNoRows):
		// Keep the generic fallback for missing profile state.
	default:
		return fmt.Errorf("load email change display name: %w", err)
	}

	return nil
}

// AccountDeletion is the product side of account deletion, run inside the
// identity transaction that holds the account lock and then deletes the user.
// Anchor's product rows cascade with the user, so it only reads the profile
// name for the goodbye email and sets DisplayName.
type AccountDeletion struct {
	UserID string

	DisplayName string
}

func (d *AccountDeletion) RunInTx(ctx context.Context, tx *sqlx.Tx) error {
	d.DisplayName = "User"

	var profileName string

	err := tx.GetContext(ctx, &profileName, `SELECT name FROM profiles WHERE user_id = $1`, d.UserID)
	switch {
	case err == nil && strings.TrimSpace(profileName) != "":
		d.DisplayName = profileName
	case err == nil:
		// Keep the generic fallback for blank profile names.
	case errors.Is(err, sql.ErrNoRows):
		// Keep the generic fallback when profile state is unexpectedly absent.
	default:
		return fmt.Errorf("load account deletion profile: %w", err)
	}

	return nil
}

func requireAffectedRows(result sql.Result, zeroRowsErr error) error {
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check affected rows: %w", err)
	}

	if rows == 0 {
		return zeroRowsErr
	}

	return nil
}
