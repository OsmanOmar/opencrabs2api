// Package speechretry handles temporary failures before audio reaches the player.
package speechretry

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type HTTPError interface {
	error
	SpeechHTTPStatus() (int, string)
}

func Do(ctx context.Context, synthesize func(context.Context) ([]byte, error)) ([]byte, error) {
	const maxWait = 90 * time.Second
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pcm, err := synthesize(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil || attempt >= 4 {
			return pcm, err
		}
		delay := (5 * time.Second) << attempt
		httpStatus := 0
		var upstream HTTPError
		var network net.Error
		switch {
		case errors.As(err, &upstream):
			status, hint := upstream.SpeechHTTPStatus()
			httpStatus = status
			switch status {
			case http.StatusTooManyRequests:
			case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				if attempt >= 1 {
					return nil, err
				}
			default:
				return nil, err
			}
			if hint := retryAfter(hint, time.Now()); hint > delay {
				delay = hint
			}
		case errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &network) && network.Timeout():
			if attempt >= 1 {
				return nil, err
			}
		default:
			return nil, err
		}
		if delay > maxWait {
			return nil, err
		}
		slog.Info("readaloud waiting to retry a speech segment", "retry", attempt+1, "upstream_status", httpStatus, "delay", delay)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func retryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	if seconds, err := strconv.ParseUint(header, 10, 63); err == nil {
		// Saturate before converting seconds to a Duration.
		return time.Duration(min(seconds, uint64(1<<31))) * time.Second
	}
	if until, err := http.ParseTime(header); err == nil {
		return until.Sub(now)
	}
	return 0
}
