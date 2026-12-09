package protocol

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"opencrabs2api/internal/jsonutil"
)

// Absorbed hardening from opencode2api v1.5.2 (e2b2a7c): a frame built from
// many lines must be bounded by cumulative size, not by the per-line scanner
// cap alone.
func TestReadSSEMultiLineFrameIsBounded(t *testing.T) {
	line := "data: " + strings.Repeat("x", 1<<20) + "\n"
	frame := strings.Repeat(line, 17) + "\n"
	err := readSSE(strings.NewReader(frame), func(string, string) error { return nil })
	if !errors.Is(err, errSSEFrameTooLarge) {
		t.Fatalf("err = %v, want errSSEFrameTooLarge", err)
	}
}

func TestStreamUsageTrackerTailIsBounded(t *testing.T) {
	observer := streamUsageObserver(Chat)
	if _, err := observer.Write([]byte(strings.Repeat("x", maxSSEFrameBytes+1))); !errors.Is(err, errSSEFrameTooLarge) {
		t.Fatalf("err = %v, want errSSEFrameTooLarge", err)
	}
	if _, err := observer.Write([]byte("data: {}\n\n")); !errors.Is(err, errSSEFrameTooLarge) {
		t.Fatalf("sticky err = %v, want errSSEFrameTooLarge", err)
	}
}

// Adjacent Responses assistant items (text then function_call) form one Chat
// assistant turn (opencode2api 14faec7 appendBridgeBlock rework).
func TestResponsesAdjacentAssistantItemsJoinOneTurn(t *testing.T) {
	var payload map[string]any
	raw := `{"model":"test-model","input":[
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Let me check."}]},
		{"type":"function_call","call_id":"c1","name":"read","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","output":"done"},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Thanks."}]}
	]}`
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	out, err := PrepareRequest(Responses, Chat, payload, "https://inference.opencrabs.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	messages := jsonutil.SliceAt(out, "messages")
	if len(messages) != 3 {
		t.Fatalf("messages = %d, want 3 (assistant+tool joined, tool result, assistant): %v", len(messages), out["messages"])
	}
	first := messages[0].(map[string]any)
	if first["role"] != "assistant" || len(jsonutil.SliceAt(first, "tool_calls")) != 1 {
		t.Fatalf("first message = %v", first)
	}
	if role := jsonutil.StringAt(messages[1].(map[string]any), "role"); role != "tool" {
		t.Fatalf("second message role = %v, want tool", messages[1])
	}
	if role := jsonutil.StringAt(messages[2].(map[string]any), "role"); role != "assistant" {
		t.Fatalf("third message role = %v, want assistant", messages[2])
	}
}
