package telemetry

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"time"
)

const (
	// exportIdleTimeout is how long a connection to the collector is kept for the
	// next export. It must be shorter than the collector's own limit, 60 seconds
	// by default. The exporters' own client keeps one for 90 seconds, and metrics
	// go out every 60: each export then took a connection the collector was
	// closing at that moment, and now and then lost.
	exportIdleTimeout = 30 * time.Second

	exportDialTimeout      = 5 * time.Second
	exportKeepAlive        = 30 * time.Second
	exportHandshakeTimeout = 5 * time.Second

	// serverClosedIdle is the text of an error net/http does not export.
	serverClosedIdle = "http: server closed idle connection"
)

// exportClient is the HTTP client of one signal's exporter, or nil for the
// exporter's own. It gives an export that lost its connection one more try, and
// nothing else: what keeps the time is the context, so the final flush stays
// within shutdownTimeout.
//
// An exporter that is given a client no longer reads the environment for its
// timeout and certificates. The timeout is read here. With certificates
// configured, the exporter keeps its own client, without the second try.
func exportClient(signal string) *http.Client {
	timeout := exportTimeout

	for _, name := range []string{"OTEL_EXPORTER_OTLP_", "OTEL_EXPORTER_OTLP_" + signal + "_"} {
		for _, file := range []string{"CERTIFICATE", "CLIENT_CERTIFICATE", "CLIENT_KEY"} {
			if os.Getenv(name+file) != "" {
				return nil
			}
		}

		if milliseconds, err := strconv.Atoi(os.Getenv(name + "TIMEOUT")); err == nil && milliseconds > 0 {
			timeout = time.Duration(milliseconds) * time.Millisecond
		}
	}

	return &http.Client{Transport: newExportTransport(exportIdleTimeout), Timeout: timeout}
}

// exportTransport sends an export, and sends it once more on a new connection
// when the first one was lost. The collector may then get it twice. That does no
// harm: a metric's value is a total with its time, and a span has its own id.
type exportTransport struct {
	kept, fresh http.RoundTripper
}

var _ http.RoundTripper = (*exportTransport)(nil)

func newExportTransport(idleTimeout time.Duration) *exportTransport {
	kept := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: exportDialTimeout, KeepAlive: exportKeepAlive}).DialContext,
		ForceAttemptHTTP2:   true,
		IdleConnTimeout:     idleTimeout,
		TLSHandshakeTimeout: exportHandshakeTimeout,
	}

	fresh := kept.Clone()
	fresh.DisableKeepAlives = true

	return &exportTransport{kept: kept, fresh: fresh}
}

func (t *exportTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.kept.RoundTrip(request)
	if err == nil || !connectionLost(err) || request.GetBody == nil || request.Context().Err() != nil {
		return response, err //nolint:wrapcheck // http.Client adds the request to it.
	}

	body, bodyErr := request.GetBody()
	if bodyErr != nil {
		return nil, err //nolint:wrapcheck // The first try's error says what happened.
	}

	again := request.Clone(request.Context())
	again.Body = body

	return t.fresh.RoundTrip(again) //nolint:wrapcheck // As above.
}

// connectionLost reports that the other side closed the connection under the
// request. A collector that cannot be reached at all is another matter: trying
// again at once would not help.
func connectionLost(err error) bool {
	for _, lost := range []error{syscall.ECONNRESET, syscall.EPIPE, net.ErrClosed, io.EOF, io.ErrUnexpectedEOF} {
		if errors.Is(err, lost) {
			return true
		}
	}

	return err.Error() == serverClosedIdle
}
