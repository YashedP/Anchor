package timestamp_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/YashedP/go-boilerplate/internal/timestamp"
)

const normalizedTimestamp = "2026-07-05T15:19:23Z"

func TestTimeJSONNormalizesToRFC3339UTCSeconds(t *testing.T) {
	t.Parallel()

	location := time.FixedZone("EDT", -4*60*60)
	value := timestamp.From(time.Date(2026, 7, 5, 11, 19, 23, 111306000, location))

	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("MarshalJSON() error = %v", err)
	}

	if string(encoded) != `"`+normalizedTimestamp+`"` {
		t.Fatalf("MarshalJSON() = %s, want UTC second precision", encoded)
	}
}

func TestTimeUnmarshalAcceptsOffsetsAndFractions(t *testing.T) {
	t.Parallel()

	var value timestamp.Time
	if err := json.Unmarshal([]byte(`"2026-07-05T11:19:23.111306-04:00"`), &value); err != nil {
		t.Fatalf("UnmarshalJSON() error = %v", err)
	}

	if got := value.String(); got != normalizedTimestamp {
		t.Fatalf("UnmarshalJSON() normalized = %s, want UTC second precision", got)
	}
}

func TestTimeSQLValueAndScan(t *testing.T) {
	t.Parallel()

	location := time.FixedZone("EDT", -4*60*60)
	value := timestamp.From(time.Date(2026, 7, 5, 11, 19, 23, 999999999, location))

	driverValue, err := value.Value()
	if err != nil {
		t.Fatalf("Value() error = %v", err)
	}

	if driverValue != normalizedTimestamp {
		t.Fatalf("Value() = %v, want RFC3339 UTC text", driverValue)
	}

	var scanned timestamp.Time
	if err := scanned.Scan("2026-07-05T11:19:23.111306-04:00"); err != nil {
		t.Fatalf("Scan(string) error = %v", err)
	}

	if got := scanned.String(); got != normalizedTimestamp {
		t.Fatalf("Scan(string) = %s, want UTC second precision", got)
	}

	if err := scanned.Scan(time.Date(2026, 7, 5, 11, 19, 23, 111306000, location)); err != nil {
		t.Fatalf("Scan(time.Time) error = %v", err)
	}

	if got := scanned.String(); got != normalizedTimestamp {
		t.Fatalf("Scan(time.Time) = %s, want UTC second precision", got)
	}
}
