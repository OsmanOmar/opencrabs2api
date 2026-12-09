package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func toolStream(arguments, id, name string, closeBlock bool) string {
	start, _ := json.Marshal(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{}}})
	delta, _ := json.Marshal(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": arguments}})
	stream := "data: {\"type\":\"message_start\",\"message\":{}}\n\ndata: " + string(start) + "\n\ndata: " + string(delta) + "\n\n"
	if closeBlock {
		stream += "data: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
	}
	return stream + "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n"
}

func TestMalformedToolCannotCloseOrFinish(t *testing.T) {
	for _, tc := range []struct {
		name, args, id, tool string
		close                bool
	}{
		{"truncated", `{"file_path":"x"`, "call_x", "Edit", true},
		{"trailing", `{"file_path":"x"}garbage`, "call_x", "Edit", true},
		{"array", `[]`, "call_x", "Edit", true},
		{"null", `null`, "call_x", "Edit", true},
		{"no-id", `{}`, "", "Edit", true},
		{"no-name", `{}`, "call_x", "", true},
		{"unclosed", `{}`, "call_x", "Edit", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			_, err := relayNativeStream(context.Background(), w, io.NopCloser(strings.NewReader(toolStream(tc.args, tc.id, tc.tool, tc.close))), "anthropic", time.Hour)
			if err == nil || !strings.Contains(w.Body.String(), "event: error") || strings.Contains(w.Body.String(), "content_block_stop") || strings.Contains(w.Body.String(), "message_stop") {
				t.Fatalf("%v %s", err, w.Body.String())
			}
		})
	}
}

func TestToolWithEmptyObjectAndTerminalReasons(t *testing.T) {
	for _, reason := range []string{"tool_use", "max_tokens", "stop_sequence", "end_turn"} {
		t.Run(reason, func(t *testing.T) {
			original := strings.ReplaceAll(toolStream(`{}`, "call_x", "tool", true), `"stop_reason":"tool_use"`, `"stop_reason":"`+reason+`"`)
			w := httptest.NewRecorder()
			_, err := relayNativeStream(context.Background(), w, io.NopCloser(strings.NewReader(original)), "anthropic", time.Hour)
			if err != nil || w.Body.String() != original {
				t.Fatalf("%v %s", err, w.Body.String())
			}
		})
	}
}

func TestServerToolInputIsPreserved(t *testing.T) {
	original := strings.ReplaceAll(toolStream(`{"query":"example"}`, "srvtoolu_a", "web_search", true), `"type":"tool_use"`, `"type":"server_tool_use"`)
	w := httptest.NewRecorder()
	_, err := relayNativeStream(context.Background(), w, io.NopCloser(strings.NewReader(original)), "anthropic", time.Hour)
	if err != nil || w.Body.String() != original {
		t.Fatalf("%v %s", err, w.Body.String())
	}
}
