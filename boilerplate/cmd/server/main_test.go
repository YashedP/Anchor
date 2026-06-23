package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"
)

var errListen = errors.New("listen failed")

func TestServeGracefulShutdown(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	server := newFakeServer(nil)

	cancel()

	if err := serve(ctx, server, time.Second); err != nil {
		t.Fatalf("graceful shutdown: %v", err)
	}

	if server.shutdownCalls != 1 {
		t.Fatalf("shutdown calls = %d, want 1", server.shutdownCalls)
	}
}

func TestServeReturnsListenFailure(t *testing.T) {
	t.Parallel()

	server := newFakeServer(errListen)

	err := serve(t.Context(), server, time.Second)
	if !errors.Is(err, errListen) {
		t.Fatalf("expected listen failure, got %v", err)
	}
}

func TestServeBoundsShutdown(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	server := newFakeServer(nil)
	server.blockShutdown = true

	cancel()

	start := time.Now()

	err := serve(ctx, server, 20*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected shutdown deadline, got %v", err)
	}

	if time.Since(start) > time.Second {
		t.Fatal("shutdown timeout was not bounded")
	}
}

type fakeServer struct {
	listenErr     error
	stopped       chan struct{}
	shutdownCalls int
	blockShutdown bool
}

func newFakeServer(listenErr error) *fakeServer {
	return &fakeServer{
		listenErr: listenErr,
		stopped:   make(chan struct{}),
	}
}

func (s *fakeServer) ListenAndServe() error {
	if s.listenErr != nil {
		return s.listenErr
	}

	<-s.stopped

	return http.ErrServerClosed
}

func (s *fakeServer) Shutdown(ctx context.Context) error {
	s.shutdownCalls++
	close(s.stopped)

	if s.blockShutdown {
		<-ctx.Done()

		return fmt.Errorf("fake shutdown: %w", ctx.Err())
	}

	return nil
}
