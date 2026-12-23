//nolint:testpackage,paralleltest // Uses the fake issuer; replaces the process-wide tracer and propagator.
package oidcverify

import (
	"context"
	"net/http"
	"testing"

	"github.com/YashedP/Anchor/internal/telemetry/telemetrytest"
)

// Hypothesis: the issuer (Google) receives Anchor's trace ids with the discovery
// or key request, because its client was given the transport for our own services.
func TestIssuerReceivesNoTraceHeader(t *testing.T) {
	requests := telemetrytest.SentUntraced(t, func(ctx context.Context, record func(*http.Request)) {
		issuer := newFakeIssuer(t, record)

		if _, err := New(issuer.server.URL, testClientID).Verify(ctx, issuer.sign(t, issuer.claims()), testNonce); err != nil {
			t.Errorf("Verify() error = %v", err)
		}
	})

	if len(requests) != 2 || requests[0].Path != "/.well-known/openid-configuration" || requests[1].Path != "/jwks" {
		t.Errorf("requests = %+v, want discovery and keys", requests)
	}
}
