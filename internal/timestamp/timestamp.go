package timestamp

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var errUnsupportedScanType = errors.New("unsupported timestamp scan type")

var (
	_ json.Marshaler   = Time{}
	_ json.Unmarshaler = (*Time)(nil)
	_ driver.Valuer    = Time{}
	_ sql.Scanner      = (*Time)(nil)
)

// Time is an application timestamp normalized to RFC 3339 UTC second precision.
//
//nolint:recvcheck // Value methods support normal use; pointer methods implement mutating JSON/SQL scan interfaces.
type Time struct {
	time.Time
}

func Now() Time {
	return From(time.Now())
}

func From(value time.Time) Time {
	return Time{Time: value.UTC().Truncate(time.Second)}
}

func Ptr(value time.Time) *Time {
	normalized := From(value)

	return &normalized
}

func PtrFrom(value *time.Time) *Time {
	if value == nil {
		return nil
	}

	return Ptr(*value)
}

func (t Time) Add(duration time.Duration) Time {
	return From(t.Time.Add(duration))
}

func (t Time) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(t.String())
	if err != nil {
		return nil, fmt.Errorf("marshal timestamp: %w", err)
	}

	return data, nil
}

func (t *Time) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("decode timestamp: %w", err)
	}

	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return fmt.Errorf("parse timestamp: %w", err)
	}

	*t = From(parsed)

	return nil
}

func (t Time) Value() (driver.Value, error) {
	return t.String(), nil
}

func (t *Time) Scan(value any) error {
	switch typed := value.(type) {
	case time.Time:
		*t = From(typed)

		return nil
	case string:
		return t.scanString(typed)
	case []byte:
		return t.scanString(string(typed))
	default:
		return fmt.Errorf("scan timestamp: %w: %T", errUnsupportedScanType, value)
	}
}

func (t Time) String() string {
	return t.Time.UTC().Truncate(time.Second).Format(time.RFC3339)
}

func (t *Time) scanString(value string) error {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return fmt.Errorf("parse timestamp: %w", err)
	}

	*t = From(parsed)

	return nil
}
