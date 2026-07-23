package ratelimit

import (
	"context"
	"time"
)

type Result struct {
	Allowed    bool
	Limit      int
	Remaining  int
	ResetAfter time.Duration
}

// Limiter defines the rate-limit backend boundary.
// consumeriface:ignore
type Limiter interface {
	Allow(ctx context.Context, key string) Result
}
