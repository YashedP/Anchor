package clientip_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/clientip"
)

func TestResolverIgnoresForwardedHeadersFromUntrustedRemote(t *testing.T) {
	t.Parallel()

	resolver := newResolver(t, clientip.Options{
		TrustedProxyCIDRs: "10.0.0.0/8",
		HeaderStrategy:    string(clientip.StrategyCloudflare),
	})
	request := newRequest("203.0.113.10:443")
	request.Header.Set("X-Forwarded-For", "198.51.100.10")
	request.Header.Set("Forwarded", `for=198.51.100.11`)
	request.Header.Set("X-Real-IP", "198.51.100.12")
	request.Header.Set("Cf-Connecting-Ip", "198.51.100.13")

	if got := resolver.Resolve(request); got != "203.0.113.10" {
		t.Fatalf("Resolve() = %q, want remote peer", got)
	}
}

func TestResolverUsesGenericHeadersFromTrustedProxyByPrecedence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		headers http.Header
		want    string
	}{
		{
			name: "x forwarded for before forwarded and x real ip",
			headers: http.Header{
				"X-Forwarded-For": []string{"198.51.100.10"},
				"Forwarded":       []string{`for=198.51.100.11`},
				"X-Real-Ip":       []string{"198.51.100.12"},
			},
			want: "198.51.100.10",
		},
		{
			name: "forwarded before x real ip",
			headers: http.Header{
				"Forwarded": []string{`for="198.51.100.11:1234"`},
				"X-Real-Ip": []string{"198.51.100.12"},
			},
			want: "198.51.100.11",
		},
		{
			name: "x real ip fallback",
			headers: http.Header{
				"X-Real-Ip": []string{"198.51.100.12"},
			},
			want: "198.51.100.12",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			resolver := newResolver(t, clientip.Options{TrustedProxyCIDRs: "10.0.0.0/8"})
			request := newRequest("10.0.0.10:443")
			request.Header = test.headers

			if got := resolver.Resolve(request); got != test.want {
				t.Fatalf("Resolve() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestResolverSelectsRightMostUntrustedForwardedForHop(t *testing.T) {
	t.Parallel()

	resolver := newResolver(t, clientip.Options{TrustedProxyCIDRs: "10.0.0.0/8, 192.0.2.0/24"})
	request := newRequest("10.0.0.10:443")
	request.Header.Set("X-Forwarded-For", "198.51.100.10, 192.0.2.20, 10.0.0.30")

	if got := resolver.Resolve(request); got != "198.51.100.10" {
		t.Fatalf("Resolve() = %q, want right-most untrusted hop", got)
	}
}

func TestResolverRejectsMalformedForwardedForChain(t *testing.T) {
	t.Parallel()

	resolver := newResolver(t, clientip.Options{TrustedProxyCIDRs: "10.0.0.0/8"})
	request := newRequest("10.0.0.10:443")
	request.Header.Set("X-Forwarded-For", "198.51.100.10, not-an-ip")

	if got := resolver.Resolve(request); got != "10.0.0.10" {
		t.Fatalf("Resolve() = %q, want trusted peer fallback for malformed chain", got)
	}
}

func TestResolverParsesIPVariants(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		remoteAddr string
		header     string
		want       string
	}{
		{name: "ipv4 remote without port", remoteAddr: "203.0.113.10", want: "203.0.113.10"},
		{name: "ipv6 remote with port", remoteAddr: "[2001:db8::1]:443", want: "2001:db8::1"},
		{name: "ipv4 mapped ipv6 remote", remoteAddr: "[::ffff:203.0.113.10]:443", want: "203.0.113.10"},
		{name: "forwarded quoted ipv6 host port", remoteAddr: "10.0.0.10:443", header: `for="[2001:db8::2]:8443"`, want: "2001:db8::2"},
		{name: "forwarded unknown fallback", remoteAddr: "10.0.0.10:443", header: "for=unknown", want: "10.0.0.10"},
		{name: "forwarded obfuscated fallback", remoteAddr: "10.0.0.10:443", header: "for=_hidden", want: "10.0.0.10"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			resolver := newResolver(t, clientip.Options{TrustedProxyCIDRs: "10.0.0.0/8"})

			request := newRequest(test.remoteAddr)
			if test.header != "" {
				request.Header.Set("Forwarded", test.header)
			}

			if got := resolver.Resolve(request); got != test.want {
				t.Fatalf("Resolve() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestResolverProviderStrategiesRequireTrustedRemote(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		strategy clientip.HeaderStrategy
		header   string
		value    string
		want     string
	}{
		{name: "cloudflare ipv6", strategy: clientip.StrategyCloudflare, header: "Cf-Connecting-Ipv6", value: "2001:db8::5", want: "2001:db8::5"},
		{name: "cloudflare ip", strategy: clientip.StrategyCloudflare, header: "Cf-Connecting-Ip", value: "198.51.100.20", want: "198.51.100.20"},
		{name: "fastly", strategy: clientip.StrategyFastly, header: "Fastly-Client-IP", value: "198.51.100.21", want: "198.51.100.21"},
		{name: "cloudfront", strategy: clientip.StrategyCloudFront, header: "CloudFront-Viewer-Address", value: "198.51.100.22:443", want: "198.51.100.22"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			resolver := newResolver(t, clientip.Options{
				TrustedProxyCIDRs: "10.0.0.0/8",
				HeaderStrategy:    string(test.strategy),
			})
			trusted := newRequest("10.0.0.10:443")
			trusted.Header.Set(test.header, test.value)

			if got := resolver.Resolve(trusted); got != test.want {
				t.Fatalf("trusted Resolve() = %q, want %q", got, test.want)
			}

			untrusted := newRequest("203.0.113.10:443")
			untrusted.Header.Set(test.header, test.value)

			if got := resolver.Resolve(untrusted); got != "203.0.113.10" {
				t.Fatalf("untrusted Resolve() = %q, want remote peer", got)
			}
		})
	}
}

func TestNewResolverRejectsInvalidOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		options clientip.Options
	}{
		{name: "invalid cidr", options: clientip.Options{TrustedProxyCIDRs: "not-a-cidr"}},
		{name: "invalid strategy", options: clientip.Options{HeaderStrategy: "akamai"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if _, err := clientip.NewResolver(test.options); err == nil {
				t.Fatal("NewResolver() error = nil, want error")
			}
		})
	}
}

func newResolver(t *testing.T, options clientip.Options) *clientip.Resolver {
	t.Helper()

	resolver, err := clientip.NewResolver(options)
	if err != nil {
		t.Fatalf("NewResolver() error = %v", err)
	}

	return resolver
}

func newRequest(remoteAddr string) *http.Request {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.example.test/resource", nil)
	if err != nil {
		panic(err)
	}

	request.RemoteAddr = remoteAddr

	return request
}

// Hypothesis: the source named for an address is not the one it came from, or an
// untrusted peer's header counts.
func TestSourceSaysWhereTheAddressCameFrom(t *testing.T) {
	t.Parallel()

	resolver, err := clientip.NewResolver(clientip.Options{TrustedProxyCIDRs: "10.0.0.0/8", HeaderStrategy: "cloudflare"})
	if err != nil {
		t.Fatal(err)
	}

	for name, test := range map[string]struct{ peer, header, value, want, address string }{
		"provider":  {"10.0.0.1:1", "Cf-Connecting-Ip", "203.0.113.9", "provider_header", "203.0.113.9"},
		"forwarded": {"10.0.0.1:1", "X-Forwarded-For", "203.0.113.9", "forwarded_header", "203.0.113.9"},
		"untrusted": {"198.51.100.1:1", "X-Forwarded-For", "203.0.113.9", "peer", "198.51.100.1"},
		"no header": {"10.0.0.1:1", "X-Other", "x", "peer", "10.0.0.1"},
		"no peer":   {"", "X-Other", "x", "none", ""},
	} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		request.RemoteAddr = test.peer
		request.Header.Set(test.header, test.value)

		if source, address := resolver.Source(request), resolver.Resolve(request); source != test.want || address != test.address {
			t.Errorf("%s: %q from %q, want %q from %q", name, address, source, test.address, test.want)
		}
	}
}
