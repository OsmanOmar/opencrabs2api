package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opencrabs2api/internal/upstream"
)

const nativeMessage = `{"id":"msg_native","type":"message","role":"assistant","model":"deepseek-v4.1-flash","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}`

func TestNativeRequestAndResponseAreLossless(t *testing.T) {
	body := `{ "model":"deepseek-v4.1-flash", "max_tokens":1,"system":[{"type":"text","text":"line\n中文🦀","cache_control":{"type":"ephemeral"}}],"thinking":{"type":"adaptive"},"output_config":{"effort":"max","format":{"type":"json_schema","schema":{"type":"object"}}},"tools":[{"name":"mcp__long_server__a_very_long_tool_name_over_the_openai_sixty_four_character_limit","strict":true,"defer_loading":true,"input_examples":[{"large":9007199254740993}],"input_schema":{"type":"object","properties":{"large":{"type":"integer"}},"required":["large"]}}],"context_management":{"edits":[]},"messages":[{"role":"user","content":[{"type":"tool_reference","tool_name":"deferred"},{"type":"text","text":"C:\\path\n\"quoted\""}]}],"future_field":{"number":9007199254740993}}`
	response := `{"type":"message","id":"msg_1","content":[{"type":"tool_use","id":"call_opaque","name":"MCP","input":{"large":9007199254740993,"s":"中文🦀\\\n"}}],"stop_reason":"tool_use","future":{"preserve":true}}`
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		if string(got) != body {
			t.Error("request was rewritten")
		}
		if r.URL.RequestURI() != "/v1/messages?beta=true" {
			t.Error(r.URL.RequestURI())
		}
		for _, h := range []string{"Anthropic-Version", "Anthropic-Beta", "Anthropic-Future-Capability", "X-Claude-Code-Session-Id"} {
			if r.Header.Get(h) != "" {
				t.Errorf("third-party header %s should not be forwarded to upstream, got %q", h, r.Header.Get(h))
			}
		}
		if r.Header.Get("User-Agent") != upstream.OpenCrabsUserAgent {
			t.Errorf("expected User-Agent %q, got %q", upstream.OpenCrabsUserAgent, r.Header.Get("User-Agent"))
		}
		if r.Header.Get("Authorization") != "Bearer upstream-test-token" || r.Header.Get("X-Api-Key") != "" || r.Header.Get("Cookie") != "" {
			t.Error("client credentials leaked")
		}
		if r.Header.Get("Anthropic-Hop") != "" {
			t.Error("hop header forwarded")
		}
		w.Header().Set("Connection", "Anthropic-Hop")
		w.Header().Set("Anthropic-Hop", "must-not-forward")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Request-Id", "upstream-request")
		w.Header().Set("Anthropic-Ratelimit-Tokens-Remaining", "42")
		_, _ = io.WriteString(w, response)
	})
	g.cfg.ProtocolMode = "native"
	r := httptest.NewRequest("POST", "/v1/messages?beta=true", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+localKey)
	r.Header.Set("X-Api-Key", "do-not-forward")
	r.Header.Set("Cookie", "do-not-forward")
	r.Header.Set("Connection", "Anthropic-Hop")
	r.Header.Set("Anthropic-Hop", "must-not-forward")
	r.Header.Set("User-Agent", "claude-cli/2.1.323 (external, sdk-cli)")
	for _, h := range []string{"Anthropic-Version", "Anthropic-Beta", "Anthropic-Future-Capability", "X-Claude-Code-Session-Id"} {
		r.Header.Set(h, "preserve-me")
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	if w.Header().Get("Anthropic-Hop") != "" {
		t.Error("response hop header forwarded")
	}
	if w.Code != 200 || w.Body.String() != response || w.Header().Get("Request-Id") != "upstream-request" || w.Header().Get("Anthropic-Ratelimit-Tokens-Remaining") != "42" {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body.String())
	}
}

func TestNativeAliasPreservesLargeIntegers(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !bytes.Contains(body, []byte("9007199254740993")) {
			t.Error("number rounded")
		}
		_, _ = io.WriteString(w, nativeMessage)
	})
	g.cfg.ProtocolMode = "native"
	w := call(g, "/v1/messages", `{"model":"opencrabs","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"x","name":"echo","input":{"n":9007199254740993}}]}]}`, localKey)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
}

func TestNativeErrorEnvelopeAndRetrySignals(t *testing.T) {
	const body = `{"type":"error","error":{"type":"invalid_request_error","message":"Unexpected value(s) for anthropic-beta: custom-beta"},"request_id":"req_native"}`
	for _, status := range []int{400, 401, 403, 422, 429, 500, 529} {
		g := setup(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Should-Retry", "false")
			w.Header().Set("Retry-After", "12")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		})
		g.cfg.ProtocolMode = "native"
		w := call(g, "/v1/messages", `{"model":"deepseek-v4.1-flash"}`, localKey)
		if w.Code != status || w.Body.String() != body || w.Header().Get("X-Should-Retry") != "false" || w.Header().Get("Retry-After") != "12" {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
}

// Since OpenCrabs 0.6.1 (#3203) the official client sends "combo" on the Chat
// route, but the proxy still publishes deepseek-v4.1-flash and rejects the bare
// combo id on Messages/Responses (live check 2026-12-09). A client using the
// new name against /v1/messages must therefore reach upstream as the
// published default, with the 0.6.2 client fingerprint.
func TestNativeComboModelResolvesToPublishedDefault(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		if err := json.Unmarshal(body, &decoded); err != nil || decoded["model"] != "deepseek-v4.1-flash" {
			t.Errorf("upstream model = %v (%v), body %s", decoded["model"], err, body)
		}
		if ua := r.Header.Get("User-Agent"); ua != "OpenCrabs/0.6.2" {
			t.Errorf("upstream User-Agent = %q, want OpenCrabs/0.6.2", ua)
		}
		_, _ = io.WriteString(w, nativeMessage)
	})
	g.cfg.ProtocolMode = "native"
	w := call(g, "/v1/messages", `{"model":"combo","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, localKey)
	if w.Code != 200 || w.Body.String() != nativeMessage {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestNativeCountTokens(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/count_tokens" {
			t.Fatal(r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"input_tokens":123}`)
	})
	g.cfg.ProtocolMode = "native"
	w := call(g, "/v1/messages/count_tokens", `{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hello"}]}`, localKey)
	if w.Code != 200 || w.Body.String() != `{"input_tokens":123}` {
		t.Fatal(w.Body.String())
	}
}

func nativeSSE() string {
	events := []map[string]any{
		{"type": "message_start", "message": map[string]any{"id": "msg_test", "type": "message", "role": "assistant", "model": "deepseek-v4.1-flash", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 19, "output_tokens": 0}}},
		{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "call_a", "name": "Read", "input": map[string]any{}}},
		{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "tool_use", "id": "call_b", "name": "Write", "input": map[string]any{}}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": "{\"file_path\":\"C:"}},
		{"type": "ping"},
		{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": "{\"n\":9007199254740993,\"text\":\"中文🦀\\n\"}"}},
		{"type": "future_event", "new_property": true},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": "\\\\tmp\\\\f.txt\"}"}},
		{"type": "content_block_stop", "index": 1},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 5}},
		{"type": "message_stop"},
	}
	var out strings.Builder
	out.WriteString(": upstream keepalive\r\n\r\n")
	for _, event := range events {
		raw, _ := json.Marshal(event)
		out.WriteString("event: " + event["type"].(string) + "\r\ndata: " + string(raw) + "\r\n\r\n")
	}
	return out.String()
}

type tinyReader struct{ io.Reader }

func (r tinyReader) Read(p []byte) (int, error) {
	if len(p) > 3 {
		p = p[:3]
	}
	return r.Reader.Read(p)
}

func TestNativeSSEFragmentationInterleavingAndOpaqueFrames(t *testing.T) {
	original := nativeSSE()
	w := httptest.NewRecorder()
	usage, err := relayNativeStream(context.Background(), w, io.NopCloser(tinyReader{strings.NewReader(original)}), "anthropic", time.Hour)
	if err != nil || w.Body.String() != original || usage.Input != 19 || usage.Output != 5 {
		t.Fatalf("%v %+v\n%s", err, usage, w.Body.String())
	}
}

func TestNativeTruncationCannotProduceSuccess(t *testing.T) {
	original := nativeSSE()
	cut := strings.LastIndex(original, "event: message_delta")
	w := httptest.NewRecorder()
	_, err := relayNativeStream(context.Background(), w, io.NopCloser(strings.NewReader(original[:cut])), "anthropic", time.Hour)
	if err == nil || !strings.Contains(w.Body.String(), "event: error") || strings.Contains(w.Body.String(), "message_stop") {
		t.Fatal(w.Body.String())
	}
}

func TestNativeHeartbeatAndCancellation(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	w := httptest.NewRecorder()
	_, err := relayNativeStream(ctx, w, reader, "anthropic", 10*time.Millisecond)
	if err == nil || !strings.Contains(w.Body.String(), "event: ping") || strings.Contains(w.Body.String(), "message_stop") {
		t.Fatal(w.Body.String(), err)
	}
	if _, err := writer.Write([]byte("x")); err == nil {
		t.Fatal("reader not closed on cancellation")
	}
}

func TestNativeOversizedUnterminatedFrameIsBounded(t *testing.T) {
	w := httptest.NewRecorder()
	_, err := relayNativeStream(context.Background(), w, io.NopCloser(strings.NewReader(strings.Repeat("x", maxSSEFrame+1))), "anthropic", time.Hour)
	if err == nil || w.Body.Len() > 1000 {
		t.Fatal("oversized frame not rejected safely")
	}
}

func TestNativeResponsesHistoryIsScopedAndPreservesParameters(t *testing.T) {
	calls := 0
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, _ := io.ReadAll(r.Body)
		if calls == 2 && (!bytes.Contains(body, []byte("9007199254740993")) || bytes.Contains(body, []byte("previous_response_id"))) {
			t.Error(string(body))
		}
		_, _ = io.WriteString(w, `{"id":"resp_native","object":"response","status":"completed","output":[{"type":"function_call","call_id":"call_x","name":"echo","arguments":"{\"n\":9007199254740993}"}]}`)
	})
	g.cfg.ProtocolMode = "native"
	first := call(g, "/v1/responses", `{"model":"deepseek-v4.1-flash","input":[{"role":"user","content":"hi","future_number":9007199254740993}]}`, localKey)
	if first.Code != 200 {
		t.Fatal(first.Body.String())
	}
	body := `{"model":"deepseek-v4.1-flash","previous_response_id":"resp_native","input":[{"type":"function_call_output","call_id":"call_x","output":"done"}]}`
	if w := call(g, "/v1/responses", body, otherKey); w.Code != 400 {
		t.Fatal("cross-key history allowed")
	}
	if w := call(g, "/v1/responses", body, localKey); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if calls != 2 {
		t.Fatal(calls)
	}
}

func TestNativeMultilineSSEHistory(t *testing.T) {
	stream := "event: response.completed\r\ndata:{\"type\":\"response.completed\",\r\ndata: \"response\":{\"id\":\"resp_a\",\"output\":[]}}\r\n\r\n"
	if got := string(completedResponse([]byte(stream))); got != `{"id":"resp_a","output":[]}` {
		t.Fatal(got)
	}
}

func TestConcurrentNativeStreamsDoNotShareToolState(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			original := nativeSSE()
			w := httptest.NewRecorder()
			_, err := relayNativeStream(context.Background(), w, io.NopCloser(tinyReader{strings.NewReader(original)}), "anthropic", time.Hour)
			if err != nil || w.Body.String() != original {
				t.Errorf("interference: %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestHoistResponsesToolImages(t *testing.T) {
	dataURL := "data:image/jpeg;base64,AAAA"
	input := map[string]any{"input": []any{
		map[string]any{"type": "message", "role": "user", "content": "look"},
		map[string]any{"type": "function_call", "name": "view_image", "call_id": "call_1", "arguments": "{}"},
		map[string]any{"type": "function_call_output", "call_id": "call_1", "output": []any{
			map[string]any{"type": "input_text", "text": "before"},
			map[string]any{"type": "input_image", "image_url": dataURL, "detail": "original"},
		}},
	}}
	if !hoistResponsesToolImages(input) {
		t.Fatal("image not hoisted")
	}
	items := input["input"].([]any)
	if len(items) != 4 {
		t.Fatalf("got %d items, want 4", len(items))
	}
	output := items[2].(map[string]any)["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("got %d output parts", len(output))
	}
	if got := output[1].(map[string]any)["text"]; got != `[tool_image call_id="call_1" index=1] attached in the following user message` {
		t.Errorf("marker = %v", got)
	}
	msg := items[3].(map[string]any)
	if msg["type"] != "message" || msg["role"] != "user" {
		t.Fatalf("attachment = %v", msg)
	}
	content := msg["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content = %v", content)
	}
	if got := content[0].(map[string]any)["text"]; got != `[tool_image call_id="call_1" index=1]` {
		t.Errorf("content marker = %v", got)
	}
	image := content[1].(map[string]any)
	if image["image_url"] != dataURL || image["detail"] != "original" {
		t.Errorf("image = %v", image)
	}
	if hoistResponsesToolImages(input) {
		t.Error("second pass changed the input")
	}
	if len(input["input"].([]any)) != 4 {
		t.Error("second pass rewrote the items")
	}
}

func TestHoistResponsesToolImagesLeavesOtherInputAlone(t *testing.T) {
	input := map[string]any{"input": []any{
		map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "done"},
	}}
	if hoistResponsesToolImages(input) {
		t.Error("text-only result rewritten")
	}
	if items, ok := input["input"].([]any); !ok || len(items) != 1 {
		t.Error("text-only items rewritten")
	}
	if hoistResponsesToolImages(map[string]any{"input": "hello"}) {
		t.Error("string input rewritten")
	}
}
