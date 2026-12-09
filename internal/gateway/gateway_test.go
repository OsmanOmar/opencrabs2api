package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opencrabs2api/internal/config"
	"opencrabs2api/internal/upstream"
)

const localKey = "local-test-key-123456789"
const otherKey = "other-test-key-987654321"
const reply = `{"id":"chatcmpl-test","object":"chat.completion","created":1700000000,"model":"deepseek-v4.1-flash","choices":[{"index":0,"message":{"role":"assistant","content":"Hello","tool_calls":[]},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15}}`
const sse = "data: {\"id\":\"chatcmpl-stream\",\"model\":\"deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"reasoning_content\":\"Think\"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"chatcmpl-stream\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello\"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"chatcmpl-stream\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":3,\"total_tokens\":15}}\n\ndata: [DONE]\n\n"

func setup(t *testing.T, handler http.HandlerFunc) *Gateway {
	t.Helper()
	t.Setenv("OPENCRABS_API_KEY", "upstream-test-token")
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c := config.Defaults()
	c.ProtocolMode = "chat"
	c.BaseURL = server.URL + "/v1"
	c.ServerKeys = []string{localKey, otherKey}
	c.DataDir = t.TempDir()
	return New(c, upstream.New(c))
}
func call(g *Gateway, path, body, key string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w
}

func TestThreeProtocolsJSONAndStreaming(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer upstream-test-token" {
			t.Error("client API key leaked or upstream key absent")
		}
		if r.URL.Path != "/v1/chat/completions" {
			t.Error(r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != "deepseek-v4.1-flash" {
			t.Errorf("model=%v", body["model"])
		}
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, sse)
		} else {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, reply)
		}
	})
	for _, tc := range []struct{ path, body, marker string }{
		{"/v1/chat/completions", `{"model":"opencrabs","messages":[{"role":"user","content":"Hi"}]}`, `"chat.completion"`},
		{"/v1/responses", `{"model":"default","input":"Hi"}`, `"object":"response"`},
		{"/v1/messages", `{"model":"opencrabs/deepseek-v4.1-flash","max_tokens":100,"messages":[{"role":"user","content":"Hi"}]}`, `"type":"message"`},
		{"/v1/chat/completions", `{"stream":true,"messages":[{"role":"user","content":"Hi"}]}`, "[DONE]"},
		{"/v1/responses", `{"stream":true,"input":"Hi"}`, "response.completed"},
		{"/v1/messages", `{"stream":true,"max_tokens":100,"messages":[{"role":"user","content":"Hi"}]}`, "message_stop"},
	} {
		t.Run(tc.path+tc.marker, func(t *testing.T) {
			w := call(g, tc.path, tc.body, localKey)
			if w.Code != 200 || !strings.Contains(w.Body.String(), tc.marker) || !strings.Contains(w.Body.String(), "Hello") {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
		})
	}
	if g.inputTokens.Load() != 72 || g.outputTokens.Load() != 18 {
		t.Fatalf("usage %d/%d", g.inputTokens.Load(), g.outputTokens.Load())
	}
}

func TestToolsAndHistoryIsolation(t *testing.T) {
	var received map[string]any
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	})
	first := call(g, "/v1/responses", `{"input":"first","tools":[{"type":"function","name":"weather","parameters":{"type":"object","properties":{}}}]}`, localKey)
	if first.Code != 200 {
		t.Fatal(first.Body.String())
	}
	if len(received["tools"].([]any)) != 1 {
		t.Fatal("function tools dropped")
	}
	var result map[string]any
	_ = json.Unmarshal(first.Body.Bytes(), &result)
	next := fmt.Sprintf(`{"previous_response_id":%q,"input":"next"}`, result["id"])
	if w := call(g, "/v1/responses", next, otherKey); w.Code != 400 {
		t.Fatal("cross-key history must be rejected")
	}
	if w := call(g, "/v1/responses", next, localKey); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if len(received["messages"].([]any)) != 3 {
		t.Fatalf("expected user, assistant, user; got %#v", received["messages"])
	}
}

func TestStreamedHistoryAndStoreFalse(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	})
	w := call(g, "/v1/responses", `{"input":"first","stream":true}`, localKey)
	raw := completedResponse(w.Body.Bytes())
	if len(raw) == 0 {
		t.Fatal(w.Body.String())
	}
	var response map[string]any
	_ = json.Unmarshal(raw, &response)
	body := fmt.Sprintf(`{"previous_response_id":%q,"input":"next","stream":true}`, response["id"])
	if next := call(g, "/v1/responses", body, localKey); next.Code != 200 {
		t.Fatal(next.Body.String())
	}
	g.history = history{}
	_ = call(g, "/v1/responses", `{"input":"private","stream":true,"store":false}`, localKey)
	if next := call(g, "/v1/responses", body, localKey); next.Code != 400 {
		t.Fatal("store:false persisted history")
	}
}

func TestUpstreamErrorsAndInvalidRequests(t *testing.T) {
	calls := 0
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
		_, _ = io.WriteString(w, "rate limit")
	})
	for _, body := range []string{`null`, `[]`, `{}`, `{"messages":"wrong"}`, `{"messages":[{"role":"user","content":"hi"}],"stream":"true"}`, `{"messages":[]} {}`} {
		if w := call(g, "/v1/chat/completions", body, localKey); w.Code != 400 {
			t.Errorf("%s => %d", body, w.Code)
		}
	}
	if w := call(g, "/v1/messages", `{}`, "wrong"); w.Code != 401 || !strings.Contains(w.Body.String(), `"type":"error"`) {
		t.Fatal(w.Body.String())
	}
	if calls != 0 {
		t.Fatal("invalid request reached upstream")
	}
	w := call(g, "/v1/chat/completions", `{"messages":[{"role":"user","content":"hi"}]}`, localKey)
	if w.Code != 429 || w.Header().Get("Retry-After") != "60" || calls != 1 {
		t.Fatalf("rate limit handling %d %v calls=%d", w.Code, w.Header(), calls)
	}
}

func TestInterruptedStreamHasErrorNotSuccessfulCompletion(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Split(sse, "data: [DONE]")[0])
	})
	for _, path := range []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"} {
		body := `{"input":"Hi","messages":[{"role":"user","content":"Hi"}],"max_tokens":100,"stream":true}`
		w := call(g, path, body, localKey)
		if !strings.Contains(w.Body.String(), "error") || strings.Contains(w.Body.String(), "response.completed") {
			t.Fatalf("truncated stream masked as success: %s", w.Body.String())
		}
	}
}

func TestCancellationReachesUpstream(t *testing.T) {
	canceled := make(chan struct{})
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": connected\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(canceled)
	})
	server := httptest.NewServer(g)
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", server.URL+"/v1/chat/completions", strings.NewReader(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
	req.Header.Set("Authorization", "Bearer "+localKey)
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	cancel()
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream not canceled")
	}
}

func TestModelsCacheAndStatusDoNotExposeCredentials(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"object":"list","data":[{"object":"model","id":"new-model"}]}`)
	})
	if err := g.RefreshModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/admin/status", nil)
	r.Header.Set("X-Api-Key", localKey)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "new-model") {
		t.Fatal(w.Body.String())
	}
	for _, secret := range []string{localKey, otherKey, "upstream-test-token"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("credential in status")
		}
	}
}

func TestUpstreamErrorDetailIsPreservedAndSecretsRedacted(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "Select Global; token upstream-test-token; key " + localKey}})
	})
	w := call(g, "/v1/chat/completions", `{"messages":[{"role":"user","content":"hi"}]}`, localKey)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "Select Global") || strings.Contains(w.Body.String(), "upstream-test-token") || strings.Contains(w.Body.String(), localKey) {
		t.Fatal(w.Body.String())
	}
}

func TestImageRoutePreservesPayload(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			t.Error(r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["prompt"] != "test image" || body["model"] != "gemini-2.5-flash-image" || body["stream"] != nil {
			t.Errorf("%v", body)
		}
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"YWJj"}]}`)
	})
	w := call(g, "/v1/images/generations", `{"prompt":"test image"}`, localKey)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "YWJj") {
		t.Fatal(w.Body.String())
	}
}

func TestRequestTimeout(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("upstream deadline did not cancel request")
		}
	})
	g.cfg.TimeoutSeconds = 1
	w := call(g, "/v1/chat/completions", `{"messages":[{"role":"user","content":"hi"}]}`, localKey)
	if w.Code != 504 {
		t.Fatalf("expected timeout, got %d %s", w.Code, w.Body.String())
	}
}
