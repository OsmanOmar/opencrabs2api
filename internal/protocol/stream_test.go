package protocol

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

// chatStreamFixture is a minimal Chat completion stream whose frames carry the
// upstream model name, as the free /inference lane does.
const chatStreamFixture = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}

data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`

// TestTranscodeStreamKeepsRequestedModel covers the gateway alias: the client
// asks for an alias, the upstream answers with the target model name, and the
// client must still see the name it asked for in every frame that carries one.
func TestTranscodeStreamKeepsRequestedModel(t *testing.T) {
	rr := httptest.NewRecorder()
	if _, _, err := TranscodeStream(context.Background(), rr, strings.NewReader(chatStreamFixture), Chat, Anthropic, "claude-opus-5"); err != nil {
		t.Fatal(err)
	}
	out := rr.Body.String()
	if !strings.Contains(out, `"model":"claude-opus-5"`) {
		t.Fatalf("message_start does not carry the requested model:\n%s", out)
	}
	if strings.Contains(out, "upstream-model") {
		t.Fatalf("upstream model leaked into the stream:\n%s", out)
	}
}

// TestTranscodeStreamFallsBackToUpstreamModel keeps the other direction: when
// the caller names no model, the upstream one labels the response.
func TestTranscodeStreamFallsBackToUpstreamModel(t *testing.T) {
	rr := httptest.NewRecorder()
	if _, _, err := TranscodeStream(context.Background(), rr, strings.NewReader(chatStreamFixture), Chat, Anthropic, ""); err != nil {
		t.Fatal(err)
	}
	if out := rr.Body.String(); !strings.Contains(out, `"model":"upstream-model"`) {
		t.Fatalf("upstream model was not used as the fallback label:\n%s", out)
	}
}

// A frame built from many lines must be bounded by cumulative size, not by
// the per-line scanner cap alone, and the usage tracker must stop consuming
// once over the limit instead of buffering without bound.
func TestSSEFrameBoundsAreEnforced(t *testing.T) {
	line := "data: " + strings.Repeat("x", 1<<20) + "\n"
	frame := strings.Repeat(line, 17) + "\n"
	if err := readSSE(strings.NewReader(frame), func(string, string) error { return nil }); !errors.Is(err, errSSEFrameTooLarge) {
		t.Fatalf("readSSE err = %v, want errSSEFrameTooLarge", err)
	}
	observer := streamUsageObserver(Chat)
	if _, err := observer.Write([]byte(frame)); !errors.Is(err, errSSEFrameTooLarge) {
		t.Fatalf("tracker err = %v, want errSSEFrameTooLarge", err)
	}
	if _, err := observer.Write([]byte("data: {}\n\n")); !errors.Is(err, errSSEFrameTooLarge) {
		t.Fatalf("tracker sticky err = %v, want errSSEFrameTooLarge", err)
	}
}
