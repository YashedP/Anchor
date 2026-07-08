package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

type UserEmail struct {
	ID        string         `db:"id"         json:"id"`
	UserID    string         `db:"user_id"    json:"-"`
	Email     string         `db:"email"      json:"email"`
	CreatedAt timestamp.Time `db:"created_at" json:"created_at"`
	UpdatedAt timestamp.Time `db:"updated_at" json:"updated_at"`
}
