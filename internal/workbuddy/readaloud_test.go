package workbuddy

import (
	"context"
	"errors"
	"net/http"
	"opencrabs2api/internal/speechretry"
	"testing"
	"time"
)

func TestReadAloudCancelDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := speechretry.Do(ctx, func(context.Context) ([]byte, error) {
			close(started)
			return nil, &Error{Status: http.StatusTooManyRequests, RetryAfter: "60"}
		})
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not release the pending retry")
	}
}

func TestReadAloudHonorsLongRetryAfter(t *testing.T) {
	for _, hint := range []string{"180", time.Now().Add(3 * time.Minute).UTC().Format(http.TimeFormat)} {
		quota := &Error{Status: http.StatusTooManyRequests, RetryAfter: hint}
		calls := 0
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := speechretry.Do(ctx, func(context.Context) ([]byte, error) {
			calls++
			return nil, quota
		})
		cancel()
		if err != quota || calls != 1 {
			t.Errorf("Retry-After %q: err = %v, calls = %d", hint, err, calls)
		}
	}
}
