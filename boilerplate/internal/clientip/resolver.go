package clientip

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

type Resolver struct {
	trusted []netip.Prefix
}

func NewResolver(rawCIDRs string) (*Resolver, error) {
	resolver := &Resolver{}

	for value := range strings.SplitSeq(rawCIDRs, ",") {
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

	if forwarded := r.forwardedFor(request.Header.Get("X-Forwarded-For")); forwarded.IsValid() {
		return forwarded.String()
	}

	if realIP, err := netip.ParseAddr(strings.TrimSpace(request.Header.Get("X-Real-IP"))); err == nil {
		return realIP.Unmap().String()
	}

	return peer.String()
}

func (r *Resolver) forwardedFor(value string) netip.Addr {
	parts := strings.Split(value, ",")
	for index := len(parts) - 1; index >= 0; index-- {
		address, err := netip.ParseAddr(strings.TrimSpace(parts[index]))
		if err != nil {
			return netip.Addr{}
		}

		address = address.Unmap()
		if !r.isTrusted(address) {
			return address
		}
	}

	return netip.Addr{}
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
