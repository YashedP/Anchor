package telemetry

import (
	"errors"
	"net/url"
	"strings"
)

// grpcPort is the usual OTLP gRPC port. This package speaks OTLP over HTTP,
// which a Collector serves on 4318.
const grpcPort = "4317"

var (
	errEndpointUnparseable = errors.New("not a URL")
	errEndpointScheme      = errors.New("scheme must be http or https, as in http://otelcol-agent:4318")
	errEndpointHost        = errors.New("host is missing")
	errEndpointCredentials = errors.New("credentials in the URL are not allowed")
	errEndpointQuery       = errors.New("query string and fragment are not allowed")
)

// parseEndpoint checks OTEL_EXPORTER_OTLP_ENDPOINT and returns the base URL
// with no trailing slash, or "" when the value is empty.
//
// The exporters do not reject a bad value: they ignore it and send to
// localhost instead. So the check happens here, and a bad value turns export
// off. The errors never quote the value, which might hold credentials.
func parseEndpoint(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		//nolint:nilnil // An empty endpoint is the documented way to keep export off, not a failure.
		return nil, nil
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, errEndpointUnparseable
	}

	switch {
	case parsed.Scheme != "http" && parsed.Scheme != "https":
		return nil, errEndpointScheme
	case parsed.Hostname() == "":
		return nil, errEndpointHost
	case parsed.User != nil:
		return nil, errEndpointCredentials
	case parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "":
		return nil, errEndpointQuery
	}

	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawPath = ""

	return parsed, nil
}
