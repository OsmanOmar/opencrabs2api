package gateway

import "testing"

func TestDeepSeekThinkingWire(t *testing.T) {
	for _, tc := range []struct {
		effort, want string
		off          bool
	}{{"none", "", true}, {"off", "", true}, {"minimal", "low", false}, {"medium", "high", false}, {"xhigh", "high", false}, {"ultra", "max", false}, {"max", "max", false}} {
		body := map[string]any{"model": "deepseek-v4.1-flash", "reasoning_effort": tc.effort}
		normalizeThinking(body)
		got, _ := body["reasoning_effort"].(string)
		if got != tc.want {
			t.Errorf("%s => %s", tc.effort, got)
		}
		typ := body["thinking"].(map[string]any)["type"]
		if (typ == "disabled") != tc.off {
			t.Errorf("%s: %v", tc.effort, typ)
		}
	}
}
