package storage

import (
	"context"
	"errors"
	"net/url"

	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"go.opentelemetry.io/otel/attribute"

	"github.com/YashedP/go-boilerplate/internal/telemetry"
)

// startCall opens the span of one storage operation. It goes around the client's
// method and not into its HTTP transport: the AWS package applies its own time
// limits and redirect rules only to its own client type. So one span covers the
// package's retries too.
//
// The key is recorded because an object's key here holds internal ids alone
// (users/{user id}/avatars/{file id}.jpg). A product that puts anything else in
// its keys, such as an uploaded file's name, must take storage.key out.
func (s *S3Storage) startCall(ctx context.Context, operation, method, key string) *storageCall {
	call := telemetry.StartClientCall(ctx, operation, method, s.host)
	call.SetAttributes(attribute.String("storage.bucket", s.bucket), attribute.String("storage.key", key))

	return &storageCall{ClientCall: call}
}

type storageCall struct {
	*telemetry.ClientCall

	status int
}

// answered notes the status and the number of tries of an operation that
// returned an answer.
func (c *storageCall) answered(metadata middleware.Metadata) {
	if response, ok := awsmiddleware.GetRawResponse(metadata).(*smithyhttp.Response); ok && response != nil && response.Response != nil {
		c.status = response.StatusCode
	}

	if attempts, ok := retry.GetAttemptResults(metadata); ok {
		c.SetAttributes(attribute.Int("storage.attempts", len(attempts.Results)))
	}
}

// done ends the span with how the operation went.
func (c *storageCall) done(err error) {
	var answer interface{ HTTPStatusCode() int }
	if errors.As(err, &answer) {
		c.status = answer.HTTPStatusCode()
	}

	if exhausted, ok := errors.AsType[*retry.MaxAttemptsError](err); ok {
		c.SetAttributes(attribute.Int("storage.attempts", exhausted.Attempt))
	}

	c.End(c.status, err)
}

// storageHost is the server's name for spans: the configured endpoint's, or
// AWS's for the region.
func storageHost(cfg S3Config) string {
	if cfg.Endpoint == "" {
		return "s3." + cfg.Region + ".amazonaws.com"
	}

	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return ""
	}

	return endpoint.Hostname()
}
