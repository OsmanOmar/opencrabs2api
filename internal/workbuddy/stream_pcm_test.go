package workbuddy

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opencrabs2api/internal/config"
)

func writePCMDelta(w io.Writer, pcm []byte) {
	fmt.Fprintf(w, "data: {\"type\":\"speech.audio.delta\",\"audio\":{\"data\":%q}}\n\n", base64.StdEncoding.EncodeToString(pcm))
}

func TestStreamPCMDeliversBeforeUpstreamCompletes(t *testing.T) {
	receivedFirst := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writePCMDelta(w, []byte{1, 2, 3})
		w.(http.Flusher).Flush()
		select {
		case <-receivedFirst:
		case <-r.Context().Done():
			return
		}
		writePCMDelta(w, []byte{4})
		fmt.Fprint(w, "data: {\"type\":\"speech.audio.done\"}\n\n")
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var got []byte
	err := newTestClient(t, server.URL, nil).StreamPCM(ctx, "测试", 16000, true, func(pcm []byte) error {
		if len(pcm) != 2 {
			t.Errorf("expected one whole sample, got %x", pcm)
		}
		if len(got) == 0 {
			close(receivedFirst)
		}
		got = append(got, pcm...)
		return nil
	})
	if err != nil || string(got) != "\x01\x02\x03\x04" {
		t.Fatalf("PCM %x, error %v", got, err)
	}
}

func TestStreamPCMNeverReplaysCommittedSamples(t *testing.T) {
	for _, tc := range []struct{ name, suffix string }{
		{"disconnect", ""},
		{"partial sample", "data: {\"type\":\"speech.audio.delta\",\"audio\":{\"data\":\"Aw==\"}}\n\ndata: [DONE]\n\n"},
		{"downstream write failure", "data: [DONE]\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				writePCMDelta(w, []byte{1, 2})
				fmt.Fprint(w, tc.suffix)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var got []byte
			err := newTestClient(t, server.URL, nil).StreamPCM(ctx, "测试", 16000, true, func(pcm []byte) error {
				got = append(got, pcm...)
				if tc.name == "downstream write failure" {
					return io.ErrUnexpectedEOF // Normally retryable before a write.
				}
				return nil
			})
			if !errors.Is(err, io.ErrUnexpectedEOF) || string(got) != "\x01\x02" || requests.Load() != 1 {
				t.Fatalf("PCM %x, requests %d, error %v", got, requests.Load(), err)
			}
		})
	}
}

func TestStreamPCMCancellationInterruptsBody(t *testing.T) {
	upstreamClosed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(upstreamClosed)
		writePCMDelta(w, []byte{1, 2})
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := newTestClient(t, server.URL, nil).StreamPCM(ctx, "测试", 16000, false, func([]byte) error {
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want canceled", err)
	}
	select {
	case <-upstreamClosed:
	case <-time.After(time.Second):
		t.Fatal("upstream request still running")
	}
}

func TestStreamPCMProgressRenewsTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 8 {
			writePCMDelta(w, []byte{1, 2})
			w.(http.Flusher).Flush()
			select {
			case <-time.After(180 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	c := newTestClient(t, server.URL, func(cfg *config.TTSConfig) { cfg.TimeoutSeconds = 1 })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	count := 0
	err := c.StreamPCM(ctx, "测试", 16000, false, func(pcm []byte) error { count += len(pcm); return nil })
	if err != nil || count != 16 {
		t.Fatalf("received %d bytes, err = %v", count, err)
	}
}

func TestPCMRequiresSuccessfulTerminal(t *testing.T) {
	var body strings.Builder
	writePCMDelta(&body, []byte{1, 2})
	body.WriteString("data: {\"type\":\"error\",\"message\":\"synthesis stopped\"}\n\n")
	if _, err := readAudio(strings.NewReader(body.String()), func([]byte) error { return nil }); err == nil || !strings.Contains(err.Error(), "synthesis stopped") {
		t.Fatalf("expected upstream error, got %v", err)
	}
}
