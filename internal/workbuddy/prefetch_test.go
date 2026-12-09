package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opencrabs2api/internal/config"
)

func TestPrefetchStartsAfterPCMAndKeepsOneAhead(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	firstStarted, releaseFirstPCM, releaseFirstEnd := make(chan struct{}), make(chan struct{}), make(chan struct{})
	secondStarted, secondReady, thirdStarted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Speech struct{ Input string } }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		switch body.Speech.Input {
		case "first":
			close(firstStarted)
			select {
			case <-releaseFirstPCM:
			case <-r.Context().Done():
				return
			}
			writePCMDelta(w, []byte("a1"))
			w.(http.Flusher).Flush()
			select {
			case <-releaseFirstEnd:
			case <-r.Context().Done():
				return
			}
			writePCMDelta(w, []byte("a2"))
		case "second":
			if attempts.Add(1) == 1 {
				close(secondStarted)
				http.Error(w, "quota", http.StatusTooManyRequests)
				return
			}
			writePCMDelta(w, []byte("b1"))
			close(secondReady)
		case "third":
			close(thirdStarted)
			writePCMDelta(w, []byte("c1"))
		default:
			t.Errorf("unexpected upstream text %q", body.Speech.Input)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	defer cancel()
	c := newTestClient(t, server.URL, func(cfg *config.TTSConfig) { cfg.MaxConcurrent = 4 })
	var pcm strings.Builder
	done := make(chan error, 1)
	go func() {
		done <- c.streamPCMChunks(ctx, []string{"first", "second", "third"}, "test-token", "", 16000, func(data []byte) error {
			pcm.Write(data)
			return nil
		})
	}()
	waitFor := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("upstream did not start or complete in time")
		}
	}
	waitFor(firstStarted)
	select {
	case <-secondStarted:
		t.Fatal("second request started before first audio")
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseFirstPCM)
	waitFor(secondReady) // A 429 and retry both happened while the first chunk was still open.
	select {
	case <-thirdStarted:
		t.Fatal("third request prefetched two chunks ahead")
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseFirstEnd)
	select {
	case err := <-done:
		if err != nil || pcm.String() != "a1a2b1c1" || attempts.Load() != 2 {
			t.Fatalf("pcm %q, second attempts %d, err %v", pcm.String(), attempts.Load(), err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestPrefetchCancellationStopsBothRequests(t *testing.T) {
	t.Parallel()
	serverEnds := make(chan struct{}, 2)
	began := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { serverEnds <- struct{}{} }()
		began <- struct{}{}
		writePCMDelta(w, []byte("ab"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := newTestClient(t, server.URL, func(cfg *config.TTSConfig) { cfg.MaxConcurrent = 2 })
	done := make(chan error, 1)
	go func() {
		done <- c.streamPCMChunks(ctx, []string{"first", "second"}, "test-token", "", 16000, func([]byte) error { return nil })
	}()
	for range 2 {
		select {
		case <-began:
		case <-ctx.Done():
			t.Fatal("both requests should be running")
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want canceled", err)
	}
	for range 2 {
		select {
		case <-serverEnds:
		case <-time.After(time.Second):
			t.Fatal("upstream not canceled")
		}
	}
}

func TestReadAloudSingleSlotStaysSerial(t *testing.T) {
	t.Parallel()
	emitted, release, second := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 2 {
			close(second)
		}
		writePCMDelta(w, []byte("ab"))
		w.(http.Flusher).Flush()
		if n == 1 {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	c := newTestClient(t, server.URL, nil) // This fixture sets MaxConcurrent to one.
	out := make(chan error, 1)
	go func() {
		samples := 0
		out <- c.streamPCMChunks(ctx, []string{"first", "second"}, "test-token", "", 16000, func([]byte) error {
			if samples == 0 {
				close(emitted)
			}
			samples++
			return nil
		})
	}()
	select {
	case <-emitted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-second:
		t.Fatal("more than one upstream request")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-out; err != nil || calls.Load() != 2 {
		t.Fatalf("requests %d, err %v", calls.Load(), err)
	}
}
