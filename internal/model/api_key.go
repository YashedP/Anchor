package model

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

type AuthKind string

const (
	AuthKindSession AuthKind = "session"
	AuthKindAPIKey  AuthKind = "api_key"
)

type APIKeyStatus string

const (
	APIKeyStatusActive    APIKeyStatus = "active"
	APIKeyStatusRevoked   APIKeyStatus = "revoked"
	APIKeyStatusExpired   APIKeyStatus = "expired"
	APIKeyStatusSuspended APIKeyStatus = "suspended"
)

type APIKeyAvailability string

const (
	APIKeyAvailabilityActive      APIKeyAvailability = "active"
	APIKeyAvailabilityNotYetValid APIKeyAvailability = "not_yet_valid"
	APIKeyAvailabilityExpired     APIKeyAvailability = "expired"
	APIKeyAvailabilitySuspended   APIKeyAvailability = "suspended"
	APIKeyAvailabilityRevoked     APIKeyAvailability = "revoked"
)

const (
	APIActionAccountRead             APIAction = "account:read"
	APIActionBillingSubscriptionRead APIAction = "billing_subscription:read"
	APIActionGoalsRead               APIAction = "goals:read"
	APIActionGoalsWrite              APIAction = "goals:write"
)

const APIKeyHashVersionHMACSHA256 = 1

var (
	errAPIKeyActionsRequired            = errors.New("api key actions required")
	errAPIKeyActionInvalid              = errors.New("invalid api key action")
	errAPIKeyActionsScanUnsupported     = errors.New("unsupported api key actions scan type")
	errAPIKeyIPAllowlistScanUnsupported = errors.New("unsupported api key ip allowlist scan type")
)

type APIAction string

//nolint:recvcheck // database/sql requires Scan on a pointer and driver.Valuer works on values.
type APIKeyActions []APIAction

//nolint:recvcheck // database/sql requires Scan on a pointer and driver.Valuer works on values.
type APIKeyIPAllowlist []string

var (
	_ driver.Valuer = APIKeyActions{}
	_ sql.Scanner   = (*APIKeyActions)(nil)
	_ driver.Valuer = APIKeyIPAllowlist{}
	_ sql.Scanner   = (*APIKeyIPAllowlist)(nil)
)

type APIKey struct {
	ID                string             `db:"id"                   json:"id"`
	KeyID             string             `db:"key_id"               json:"key_id"`
	UserID            string             `db:"user_id"              json:"-"`
	Name              string             `db:"name"                 json:"name"`
	KeyPrefix         string             `db:"key_prefix"           json:"key_prefix"`
	KeyHash           string             `db:"key_hash"             json:"-"`
	HashVersion       int                `db:"hash_version"         json:"-"`
	Actions           APIKeyActions      `db:"actions"              json:"actions"`
	Status            APIKeyStatus       `db:"status"               json:"status"`
	Availability      APIKeyAvailability `db:"availability"         json:"availability"`
	NotBefore         *timestamp.Time    `db:"not_before"           json:"not_before,omitempty"`
	ExpiresAt         *timestamp.Time    `db:"expires_at"           json:"expires_at,omitempty"`
	RevokedAt         *timestamp.Time    `db:"revoked_at"           json:"revoked_at,omitempty"`
	RevokedReason     string             `db:"revoked_reason"       json:"revoked_reason,omitempty"`
	LastUsedAt        *timestamp.Time    `db:"last_used_at"         json:"last_used_at,omitempty"`
	LastUsedIP        string             `db:"last_used_ip"         json:"last_used_ip,omitempty"`
	LastUsedUserAgent string             `db:"last_used_user_agent" json:"last_used_user_agent,omitempty"`
	IPAllowlist       APIKeyIPAllowlist  `db:"ip_allowlist"         json:"ip_allowlist,omitempty"`
	CreatedAt         timestamp.Time     `db:"created_at"           json:"created_at"`
	UpdatedAt         timestamp.Time     `db:"updated_at"           json:"updated_at"`
}

type APIKeyListResponse struct {
	Items          []*APIKey `json:"items"`
	Limit          int       `json:"limit"`
	TotalCount     int       `json:"total_count"`
	PageStart      int       `json:"page_start"`
	NextCursor     string    `json:"next_cursor,omitempty"`
	PreviousCursor string    `json:"previous_cursor,omitempty"`
}

type APIKeyCreateResponse struct {
	APIKey *APIKey `json:"api_key"`
	Secret string  `json:"secret"`
}

func (key *APIKey) EffectiveAvailability(at timestamp.Time) APIKeyAvailability {
	switch key.Status {
	case APIKeyStatusRevoked:
		return APIKeyAvailabilityRevoked
	case APIKeyStatusSuspended:
		return APIKeyAvailabilitySuspended
	case APIKeyStatusExpired:
		return APIKeyAvailabilityExpired
	case APIKeyStatusActive:
	}

	if key.ExpiresAt != nil && !at.Before(key.ExpiresAt.Time) {
		return APIKeyAvailabilityExpired
	}

	if key.NotBefore != nil && at.Before(key.NotBefore.Time) {
		return APIKeyAvailabilityNotYetValid
	}

	return APIKeyAvailabilityActive
}

func (actions APIKeyActions) Value() (driver.Value, error) {
	// database/sql calls Value when writing APIKeyActions to the single actions column.
	normalized, err := NormalizeAPIKeyActions(actions.Strings())
	if err != nil {
		return nil, err
	}

	encoded, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("marshal api key actions: %w", err)
	}

	return string(encoded), nil
}

func (actions APIKeyActions) Strings() []string {
	values := make([]string, 0, len(actions))
	for _, action := range actions {
		values = append(values, string(action))
	}

	return values
}

func (actions *APIKeyActions) Scan(value any) error {
	// database/sql calls Scan when reading the actions column back into typed APIKeyActions.
	switch typed := value.(type) {
	case string:
		return actions.scanJSON([]byte(typed))
	case []byte:
		return actions.scanJSON(typed)
	default:
		return fmt.Errorf("scan api key actions: %w: %T", errAPIKeyActionsScanUnsupported, value)
	}
}

func (actions *APIKeyActions) scanJSON(raw []byte) error {
	var decoded []string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return fmt.Errorf("unmarshal api key actions: %w", err)
	}

	normalized, err := NormalizeAPIKeyActions(decoded)
	if err != nil {
		return err
	}

	*actions = normalized

	return nil
}

func (allowlist APIKeyIPAllowlist) Value() (driver.Value, error) {
	// database/sql calls Value when writing APIKeyIPAllowlist to the single ip_allowlist column.
	encoded, err := json.Marshal(allowlist)
	if err != nil {
		return nil, fmt.Errorf("marshal api key ip allowlist: %w", err)
	}

	return string(encoded), nil
}

func (allowlist APIKeyIPAllowlist) Strings() []string {
	values := make([]string, 0, len(allowlist))
	for _, value := range allowlist {
		values = append(values, value)
	}

	return values
}

func (allowlist *APIKeyIPAllowlist) Scan(value any) error {
	// database/sql calls Scan when reading the ip_allowlist column back into typed APIKeyIPAllowlist.
	switch typed := value.(type) {
	case string:
		return allowlist.scanJSON([]byte(typed))
	case []byte:
		return allowlist.scanJSON(typed)
	default:
		return fmt.Errorf("scan api key ip allowlist: %w: %T", errAPIKeyIPAllowlistScanUnsupported, value)
	}
}

func (allowlist *APIKeyIPAllowlist) scanJSON(raw []byte) error {
	var decoded []string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return fmt.Errorf("unmarshal api key ip allowlist: %w", err)
	}

	*allowlist = APIKeyIPAllowlist(decoded)

	return nil
}

func APIActionAllows(actions []APIAction, required APIAction) bool {
	for _, action := range actions {
		if action == required {
			return true
		}

		if action == APIActionGoalsWrite && required == APIActionGoalsRead {
			return true
		}
	}

	return false
}

func NormalizeAPIKeyActions(actions []string) (APIKeyActions, error) {
	seen := make(map[string]struct{}, len(actions))
	normalized := make(APIKeyActions, 0, len(actions))

	for _, action := range actions {
		action = strings.TrimSpace(action)
		if !IsAPIKeyAction(action) {
			return nil, fmt.Errorf("%w: %q", errAPIKeyActionInvalid, action)
		}

		if _, ok := seen[action]; ok {
			continue
		}

		seen[action] = struct{}{}
		normalized = append(normalized, APIAction(action))
	}

	if len(normalized) == 0 {
		return nil, errAPIKeyActionsRequired
	}

	slices.Sort(normalized)

	return normalized, nil
}

func IsAPIKeyAction(value string) bool {
	switch APIAction(value) {
	case APIActionAccountRead, APIActionBillingSubscriptionRead, APIActionGoalsRead, APIActionGoalsWrite:
		return true
	default:
		return false
	}
}
