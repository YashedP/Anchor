package telemetry

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
)

// ErrorKind names why an outbound call or a statement got no usable answer, as
// a short word for error.type: "timeout", "dns", "connection_refused", or
// "sqlstate_40001" for PostgreSQL, or "sqlite_busy" for SQLite. It never returns the error's text, which can
// quote the whole URL with its query string, or a stored value. An error
// it does not know is named by the Go type of its innermost cause.
func ErrorKind(err error) string {
	if err == nil {
		return ""
	}

	if kind := SQLStateKind(err); kind != "" {
		return kind
	}

	if kind := SQLiteKind(err); kind != "" {
		return kind
	}

	if kind := connectionErrorKind(err); kind != "" {
		return kind
	}

	for {
		cause := errors.Unwrap(err)
		if cause == nil {
			return fmt.Sprintf("%T", err)
		}

		err = cause
	}
}

// SQLStateKind is ErrorKind for an error PostgreSQL answered with, and "" for
// any other.
func SQLStateKind(err error) string {
	var state interface{ SQLState() string }
	if errors.As(err, &state) && state.SQLState() != "" {
		return "sqlstate_" + state.SQLState()
	}

	return ""
}

func connectionErrorKind(err error) string {
	var (
		dnsErr     *net.DNSError
		netErr     net.Error
		certErr    *tls.CertificateVerificationError
		unknownErr x509.UnknownAuthorityError
		hostErr    x509.HostnameError
		recordErr  tls.RecordHeaderError
		alertErr   tls.AlertError
	)

	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &dnsErr):
		return "dns"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.As(err, &certErr), errors.As(err, &unknownErr), errors.As(err, &hostErr):
		return "tls_certificate"
	case errors.As(err, &recordErr), errors.As(err, &alertErr):
		return "tls"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return "connection_reset"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	default:
		return ""
	}
}
