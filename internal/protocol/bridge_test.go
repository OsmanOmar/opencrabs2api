package protocol

import (
	"encoding/json"
	"testing"

	"opencrabs2api/internal/jsonutil"
)

// Output limits are carried through conversion verbatim. Earlier adapted
// code floored tiny budgets for a Zen endpoint that rejected them; this
// gateway's upstream accepts max_tokens as low as 1 (verified live
// 2026-12-09), so no floor is applied anywhere.
func TestTranscodedMaxTokensPreservedVerbatim(t *testing.T) {
	probe := map[string]any{"model": "deepseek-v4.1-flash", "max_tokens": float64(5),
		"messages": []any{map[string]any{"role": "user", "content": "Reply with OK."}}}
	out, err := PrepareRequest(Anthropic, Chat, probe, "https://inference.opencrabs.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	if out["max_tokens"] != float64(5) {
		t.Fatalf("tiny limit changed: %v", out["max_tokens"])
	}
	quiet := map[string]any{"model": "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	out, err = PrepareRequest(Anthropic, Chat, quiet, "https://inference.opencrabs.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	if out["max_tokens"] != nil {
		t.Fatalf("missing limit should stay missing: %v", out["max_tokens"])
	}
}

// Adjacent Responses assistant items (text then function_call) form one Chat
// assistant turn, so interleaved text and tool calls stay in a single turn.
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
}
