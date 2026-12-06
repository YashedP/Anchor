package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

type User struct {
	ID           string         `db:"id"            json:"id"`
	Email        string         `db:"email"         json:"email"`
	PasswordHash *string        `db:"password_hash" json:"-"` // Nullable for passwordless users
	PendingEmail *string        `db:"pending_email" json:"pending_email,omitempty"`
	CreatedAt    timestamp.Time `db:"created_at"    json:"created_at"`
}

type UserResponse struct {
	ID           string         `json:"id"`
	Email        string         `json:"email"`
	PendingEmail *string        `json:"pending_email,omitempty"`
	CreatedAt    timestamp.Time `json:"created_at"`
	HasPassword  bool           `json:"has_password"`
}

type MeResponse struct {
	User         *UserResponse       `json:"user"`
	Profile      *Profile            `json:"profile"`
	Subscription *Subscription       `json:"subscription"`
	Entitlements SessionEntitlements `json:"entitlements"`
}

func (u *User) HasPasswordConfigured() bool {
	return u.PasswordHash != nil && *u.PasswordHash != ""
}

func NewUserResponse(u *User) *UserResponse {
	if u == nil {
		return nil
	}

	return &UserResponse{
		ID:           u.ID,
		Email:        u.Email,
		PendingEmail: u.PendingEmail,
		CreatedAt:    u.CreatedAt,
		HasPassword:  u.HasPasswordConfigured(),
	}
}
