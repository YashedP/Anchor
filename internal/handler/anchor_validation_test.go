//nolint:testpackage // Same-package test exercises the request DTO's custom validation contract.
package handler

import (
	"errors"
	"net/http"
	"testing"

	"github.com/YashedP/Anchor/internal/api"
	"github.com/YashedP/Anchor/internal/service"
	"github.com/YashedP/Anchor/internal/validation"
)

func TestSettingsRequestValidationIdentifiesInvalidFields(t *testing.T) {
	t.Parallel()

	token := "short"
	userKey := "abcdefghijklmnopqrstuvwxyz1234"
	err := settingsRequest{
		HomeTimezone:               "America/Not_A_Zone",
		QuietStart:                 "25:00",
		QuietEnd:                   "07:00",
		PushoverApplicationToken:   &token,
		PushoverUserKey:            &userKey,
		DefaultEscalationThreshold: 10,
		DefaultMaximumPrompts:      5,
	}.Validate()

	var validationErr *validation.ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("Validate() error = %v, want validation error", err)
	}

	fields := validationErr.Fields()
	for _, field := range []string{
		"home_timezone",
		"quiet_start",
		"pushover_application_token",
		"default_maximum_prompts",
	} {
		if fields[field] == "" {
			t.Errorf("Validate() missing field %q: %#v", field, fields)
		}
	}

	if fields["quiet_end"] != "" {
		t.Errorf("Validate() quiet_end = %q, want valid", fields["quiet_end"])
	}

	if fields["pushover_user_key"] != "" {
		t.Errorf("Validate() pushover_user_key = %q, want valid", fields["pushover_user_key"])
	}
}

func TestMapAnchorAPIErrorIdentifiesInvalidSnoozeTime(t *testing.T) {
	t.Parallel()

	err := mapAnchorAPIError(service.ErrInvalidSnoozeTime)
	if !api.IsProblem(err, http.StatusUnprocessableEntity, "invalid_snooze_time") {
		t.Fatalf("mapAnchorAPIError() = %v, want invalid_snooze_time problem", err)
	}
}
