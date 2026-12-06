package model

import "github.com/YashedP/go-boilerplate/internal/timestamp"

// Profile is the product-side account record. OnboardedAt is frontend UX
// state, never an authorization check.
type Profile struct {
	ID          string          `db:"id"           json:"id"`
	UserID      string          `db:"user_id"      json:"user_id"`
	Name        string          `db:"name"         json:"name"`
	OnboardedAt *timestamp.Time `db:"onboarded_at" json:"onboarded_at,omitempty"`
	CreatedAt   timestamp.Time  `db:"created_at"   json:"created_at"`
	UpdatedAt   timestamp.Time  `db:"updated_at"   json:"updated_at"`
}

// RequiresOnboarding reports whether the frontend should route the user to
// onboarding. A missing profile requires it.
func (p *Profile) RequiresOnboarding() bool {
	return p == nil || p.OnboardedAt == nil
}
