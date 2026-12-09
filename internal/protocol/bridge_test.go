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
	big := map[string]any{"model": "deepseek-v4.1-flash", "max_tokens": float64(128000),
		"messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	out, err = PrepareRequest(Anthropic, Responses, big, "https://inference.opencrabs.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	if out["max_output_tokens"] != float64(128000) {
		t.Fatalf("normal limit changed: %v", out["max_output_tokens"])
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

func TestAnthropicToResponsesConversionPreservesEffortAndLimit(t *testing.T) {
	var payload map[string]any
	if err := json.Unmarshal([]byte(`{"model":"deepseek-v4.1-flash","max_tokens":128000,"thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"},"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"read","input_schema":{"type":"object"}}]}`), &payload); err != nil {
		t.Fatal(err)
	}
	out, err := PrepareRequest(Anthropic, Responses, payload, "https://inference.opencrabs.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	if jsonutil.StringAt(out, "reasoning", "effort") != "xhigh" {
		t.Fatalf("effort not preserved: %v", out["reasoning"])
	}
	if out["max_output_tokens"] != float64(128000) {
		t.Fatalf("limit not preserved: %v", out["max_output_tokens"])
	}
}
