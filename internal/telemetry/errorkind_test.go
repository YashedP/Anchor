package telemetry_test

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"syscall"
	"testing"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

func TestErrorKindNamesTheCauseAndNeverItsText(t *testing.T) {
	t.Parallel()

	inURL := func(err error) error {
		return fmt.Errorf("send: %w", &url.Error{Op: "Get", URL: "https://example.com/?key=secret", Err: err})
	}

	for want, err := range map[string]error{
		"":                    nil,
		"canceled":            inURL(context.Canceled),
		"timeout":             inURL(context.DeadlineExceeded),
		"dns":                 inURL(&net.OpError{Op: "dial", Err: &net.DNSError{Name: "example.com", IsTimeout: true}}),
		"connection_refused":  inURL(&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}),
		"connection_reset":    inURL(&net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)}),
		"unexpected_eof":      inURL(io.EOF),
		"tls_certificate":     inURL(x509.UnknownAuthorityError{}),
		"*errors.errorString": inURL(errors.New("secret")), //nolint:err113 // An error of no known kind.
	} {
		if got := telemetry.ErrorKind(err); got != want {
			t.Errorf("ErrorKind(%v) = %q, want %q", err, got, want)
		}
	}
}
