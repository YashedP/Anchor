package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

type Profile struct {
	ID        string         `db:"id"         json:"id"`
	UserID    string         `db:"user_id"    json:"user_id"`
	Name      string         `db:"name"       json:"name"`
	CreatedAt timestamp.Time `db:"created_at" json:"created_at"`
	UpdatedAt timestamp.Time `db:"updated_at" json:"updated_at"`
}
