//nolint:testpackage // Package-local tests exercise private proxy-chain parsing.
package clientip

import (
	"context"
	"net/http/httptest"
	"testing"
)

func TestResolverTrustBoundary(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		cidrs      string
		remoteAddr string
		forwarded  string
		realIP     string
		want       string
	}{
		{
			name:       "direct client cannot spoof forwarded headers",
			remoteAddr: "198.51.100.10:4242",
			forwarded:  "203.0.113.7",
			realIP:     "203.0.113.8",
			want:       "198.51.100.10",
		},
		{
			name:       "trusted proxy uses first untrusted address from right",
			cidrs:      "10.0.0.0/8,192.168.0.0/16",
			remoteAddr: "10.0.0.5:443",
			forwarded:  "203.0.113.9, 192.168.1.2, 10.0.0.4",
			want:       "203.0.113.9",
		},
		{
			name:       "trusted proxy falls back to real IP",
			cidrs:      "10.0.0.0/8",
			remoteAddr: "10.0.0.5:443",
			forwarded:  "invalid",
			realIP:     "2001:db8::10",
			want:       "2001:db8::10",
		},
		{
			name:       "ipv6 peer is parsed",
			remoteAddr: "[2001:db8::1]:443",
			want:       "2001:db8::1",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			resolver, err := NewResolver(test.cidrs)
			if err != nil {
				t.Fatalf("create resolver: %v", err)
			}

			request := httptest.NewRequestWithContext(context.Background(), "GET", "/", nil)
			request.RemoteAddr = test.remoteAddr
			request.Header.Set("X-Forwarded-For", test.forwarded)
			request.Header.Set("X-Real-IP", test.realIP)

			if got := resolver.Resolve(request); got != test.want {
				t.Fatalf("Resolve() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestNewResolverRejectsInvalidCIDR(t *testing.T) {
	t.Parallel()

	if _, err := NewResolver("not-a-cidr"); err == nil {
		t.Fatal("expected invalid CIDR error")
	}
}
