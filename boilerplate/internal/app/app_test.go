//nolint:testpackage // The startup guard is intentionally kept private to the composition root.
package app

import (
	"context"
	"errors"
	"strings"
	"testing"
)

var errBillingStateLookup = errors.New("billing state lookup failed")

type billingStateReaderStub struct {
	called bool
	state  bool
	err    error
}

func (s *billingStateReaderStub) HasBillingState(context.Context) (bool, error) {
	s.called = true

	return s.state, s.err
}

func TestValidateBillingState(t *testing.T) {
	t.Parallel()

	t.Run("enabled billing skips durable state guard", func(t *testing.T) {
		t.Parallel()

		reader := &billingStateReaderStub{state: true}
		if err := validateBillingState(context.Background(), true, reader); err != nil {
			t.Fatalf("validateBillingState() error = %v", err)
		}

		if reader.called {
			t.Fatal("HasBillingState() called while billing is enabled")
		}
	})

	t.Run("disabled billing accepts free database", func(t *testing.T) {
		t.Parallel()

		reader := &billingStateReaderStub{}
		if err := validateBillingState(context.Background(), false, reader); err != nil {
			t.Fatalf("validateBillingState() error = %v", err)
		}

		if !reader.called {
			t.Fatal("HasBillingState() was not called")
		}
	})

	t.Run("disabled billing rejects provider state with remediation", func(t *testing.T) {
		t.Parallel()

		reader := &billingStateReaderStub{state: true}

		err := validateBillingState(context.Background(), false, reader)
		if !errors.Is(err, ErrBillingStatePresent) {
			t.Fatalf("validateBillingState() error = %v, want ErrBillingStatePresent", err)
		}

		if !strings.Contains(err.Error(), "BILLING_ENABLED=false") {
			t.Fatalf("validateBillingState() error = %q, want remediation", err)
		}
	})

	t.Run("lookup failure remains discoverable", func(t *testing.T) {
		t.Parallel()

		reader := &billingStateReaderStub{err: errBillingStateLookup}

		err := validateBillingState(context.Background(), false, reader)
		if !errors.Is(err, errBillingStateLookup) {
			t.Fatalf("validateBillingState() error = %v, want wrapped lookup error", err)
		}
	})
}
