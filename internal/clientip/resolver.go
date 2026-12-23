package clientip

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

var ErrInvalidHeaderStrategy = errors.New("invalid client IP header strategy")

type HeaderStrategy string

const (
	StrategyGeneric    HeaderStrategy = "generic"
	StrategyCloudflare HeaderStrategy = "cloudflare"
	StrategyFastly     HeaderStrategy = "fastly"
	StrategyCloudFront HeaderStrategy = "cloudfront"
)

type Options struct {
	TrustedProxyCIDRs string
	HeaderStrategy    string
}

type Resolver struct {
	trusted  []netip.Prefix
	strategy HeaderStrategy
}

func NewResolver(options Options) (*Resolver, error) {
	strategy, err := parseHeaderStrategy(options.HeaderStrategy)
	if err != nil {
		return nil, err
	}

	resolver := &Resolver{
		strategy: strategy,
	}

	for value := range strings.SplitSeq(options.TrustedProxyCIDRs, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}

		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("parse trusted proxy CIDR %q: %w", value, err)
		}

		resolver.trusted = append(resolver.trusted, prefix.Masked())
	}

	return resolver, nil
}

func (r *Resolver) Resolve(request *http.Request) string {
	peer, ok := parseRemoteAddr(request.RemoteAddr)
	if !ok {
		return ""
	}

	if !r.isTrusted(peer) {
		return peer.String()
	}

	if providerIP := r.providerHeader(request); providerIP.IsValid() {
		return providerIP.String()
	}

	if genericIP := r.genericHeader(request); genericIP.IsValid() {
		return genericIP.String()
	}

	return peer.String()
}

// Source says where Resolve takes the request's address from: "provider_header",
// "forwarded_header", "peer" (the connection itself), or "none".
func (r *Resolver) Source(request *http.Request) string {
	peer, ok := parseRemoteAddr(request.RemoteAddr)

	switch {
	case !ok:
		return "none"
	case !r.isTrusted(peer):
		return "peer"
	case r.providerHeader(request).IsValid():
		return "provider_header"
	case r.genericHeader(request).IsValid():
		return "forwarded_header"
	default:
		return "peer"
	}
}

func parseHeaderStrategy(value string) (HeaderStrategy, error) {
	strategy := HeaderStrategy(strings.ToLower(strings.TrimSpace(value)))
	if strategy == "" {
		return StrategyGeneric, nil
	}

	switch strategy {
	case StrategyGeneric, StrategyCloudflare, StrategyFastly, StrategyCloudFront:
		return strategy, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidHeaderStrategy, value)
	}
}

func (r *Resolver) providerHeader(request *http.Request) netip.Addr {
	switch r.strategy {
	case StrategyCloudflare:
		if connectingIPv6 := singleIPHeader(request.Header.Get("Cf-Connecting-Ipv6")); connectingIPv6.IsValid() {
			return connectingIPv6
		}

		if connectingIP := singleIPHeader(request.Header.Get("Cf-Connecting-Ip")); connectingIP.IsValid() {
			return connectingIP
		}

		if trueClientIP := singleIPHeader(request.Header.Get("True-Client-Ip")); trueClientIP.IsValid() {
			return trueClientIP
		}
	case StrategyFastly:
		if fastlyIP := singleIPHeader(request.Header.Get("Fastly-Client-Ip")); fastlyIP.IsValid() {
			return fastlyIP
		}
	case StrategyCloudFront:
		if viewerAddress := cloudFrontViewerAddress(request.Header.Get("Cloudfront-Viewer-Address")); viewerAddress.IsValid() {
			return viewerAddress
		}
	case StrategyGeneric:
		return netip.Addr{}
	}

	return netip.Addr{}
}

func (r *Resolver) genericHeader(request *http.Request) netip.Addr {
	if forwardedFor := r.forwardedFor(request.Header.Get("X-Forwarded-For")); forwardedFor.IsValid() {
		return forwardedFor
	}

	if forwarded := r.forwarded(request.Header.Get("Forwarded")); forwarded.IsValid() {
		return forwarded
	}

	if realIP := singleIPHeader(request.Header.Get("X-Real-IP")); realIP.IsValid() {
		return realIP
	}

	return netip.Addr{}
}

func singleIPHeader(value string) netip.Addr {
	address, err := netip.ParseAddr(strings.TrimSpace(value))
	if err != nil {
		return netip.Addr{}
	}

	return address.Unmap()
}

func cloudFrontViewerAddress(value string) netip.Addr {
	value = strings.TrimSpace(value)
	if value == "" {
		return netip.Addr{}
	}

	if host, _, err := net.SplitHostPort(value); err == nil {
		return singleIPHeader(strings.Trim(host, "[]"))
	}

	return singleIPHeader(strings.Trim(value, "[]"))
}

func (r *Resolver) forwardedFor(value string) netip.Addr {
	parts := strings.Split(value, ",")
	for _, part := range slices.Backward(parts) {
		address := singleIPHeader(part)
		if !address.IsValid() {
			return netip.Addr{}
		}

		if !r.isTrusted(address) {
			return address
		}
	}

	return netip.Addr{}
}

func (r *Resolver) forwarded(value string) netip.Addr {
	parts := strings.Split(value, ",")
	for _, part := range slices.Backward(parts) {
		address := forwardedForParam(part)
		if !address.IsValid() {
			continue
		}

		if !r.isTrusted(address) {
			return address
		}
	}

	return netip.Addr{}
}

func forwardedForParam(element string) netip.Addr {
	for part := range strings.SplitSeq(element, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "for") {
			continue
		}

		return parseForwardedForValue(value)
	}

	return netip.Addr{}
}

func parseForwardedForValue(value string) netip.Addr {
	value = strings.Trim(strings.TrimSpace(value), `"`)
	if value == "" || strings.EqualFold(value, "unknown") || strings.HasPrefix(value, "_") {
		return netip.Addr{}
	}

	if strings.HasPrefix(value, "[") {
		host, _, err := net.SplitHostPort(value)
		if err == nil {
			return singleIPHeader(strings.Trim(host, "[]"))
		}

		return singleIPHeader(strings.Trim(value, "[]"))
	}

	if address := singleIPHeader(value); address.IsValid() {
		return address
	}

	host, _, err := net.SplitHostPort(value)
	if err != nil {
		return netip.Addr{}
	}

	return singleIPHeader(host)
}

func (r *Resolver) isTrusted(address netip.Addr) bool {
	address = address.Unmap()
	for _, prefix := range r.trusted {
		if prefix.Contains(address) {
			return true
		}
	}

	return false
}

func parseRemoteAddr(value string) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(value)
	if err != nil {
		host = value
	}

	address, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return netip.Addr{}, false
	}

	return address.Unmap(), true
}
