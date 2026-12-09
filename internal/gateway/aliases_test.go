package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opencrabs2api/internal/config"
	"opencrabs2api/internal/upstream"
)

const customAlias = "claude-opencrabs"

func TestAliasRoutesAllProtocolsAndModes(t *testing.T) {
	for _, mode := range []string{"native", "chat"} {
		for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"} {
			for _, stream := range []bool{false, true} {
				t.Run(mode+path+map[bool]string{true: "/sse", false: "/json"}[stream], func(t *testing.T) {
					g := setup(t, func(w http.ResponseWriter, r *http.Request) {
						var request map[string]json.RawMessage
						_ = json.NewDecoder(r.Body).Decode(&request)
						if string(request["model"]) != `"deepseek-v4.1-flash"` {
							t.Errorf("upstream model %s", request["model"])
						}
						if mode == "native" && !bytes.Contains(request["future_integer"], []byte("9007199254740993")) {
							t.Error("integer lost on request")
						}
						if stream {
							w.Header().Set("Content-Type", "text/event-stream")
							if mode == "chat" || path == "/v1/chat/completions" {
								_, _ = io.WriteString(w, sse)
							} else if path == "/v1/messages" {
								_, _ = io.WriteString(w, nativeSSE())
							} else {
								_, _ = io.WriteString(w, "event: response.completed\r\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_a\",\"model\":\"deepseek-v4.1-flash\",\"status\":\"completed\",\"output\":[],\"n\":9007199254740993}}\r\n\r\n")
							}
						} else {
							w.Header().Set("Content-Type", "application/json")
							if mode == "chat" || path == "/v1/chat/completions" {
								_, _ = io.WriteString(w, reply)
							} else if path == "/v1/messages" {
								_, _ = io.WriteString(w, nativeMessage)
							} else {
								_, _ = io.WriteString(w, `{"id":"resp_a","object":"response","status":"completed","model":"deepseek-v4.1-flash","output":[],"n":9007199254740993}`)
							}
						}
					})
					g.cfg.ProtocolMode = mode
					g.cfg.Models.Aliases = map[string]string{customAlias: "deepseek-v4.1-flash"}
					body, _ := json.Marshal(map[string]any{"model": customAlias, "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "input": "hi", "stream": stream, "max_tokens": 128, "future_integer": json.Number("9007199254740993")})
					w := call(g, path, string(body), localKey)
					if w.Code != 200 || !strings.Contains(w.Body.String(), `"model":"`+customAlias+`"`) {
						t.Fatalf("%d %s", w.Code, w.Body.String())
					}
					if w.Header().Get("X-OpenCrabs2API-Model") != "deepseek-v4.1-flash" || w.Header().Get("X-OpenCrabs2API-Model-Alias") != customAlias {
						t.Fatal(w.Header())
					}
					if mode == "native" && path == "/v1/responses" && !strings.Contains(w.Body.String(), "9007199254740993") {
						t.Fatal("response integer rounded")
					}
				})
			}
		}
	}
}

func TestRelabelOnlyModelMetadata(t *testing.T) {
	raw := []byte(`{"model":"deepseek","content":[{"type":"tool_use","id":"x","input":{"model":"keep-tool-model","n":9007199254740993}}],"future_number":1e100,"response":{"model":"keep-future-model"}}`)
	labeled := relabelResponseModel(raw, customAlias)
	if !bytes.Contains(labeled, []byte(`"model":"claude-opencrabs"`)) || !bytes.Contains(labeled, []byte(`"model":"keep-tool-model"`)) || !bytes.Contains(labeled, []byte(`"model":"keep-future-model"`)) || !bytes.Contains(labeled, []byte("9007199254740993")) || !bytes.Contains(labeled, []byte("1e100")) {
		t.Fatal(string(labeled))
	}
	for _, raw := range []string{`{"model":null}`, `{"input_tokens":123}`, `{"type":"error","message":{"model":"deepseek"},"error":{"message":"keep"}}`} {
		if got := string(relabelResponseModel([]byte(raw), customAlias)); got != raw {
			t.Fatal(got)
		}
	}
	frame := "id: keep\r\nretry: 2000\r\n: comment\r\nevent: message_start\r\ndata:{\"type\":\"message_start\",\r\ndata: \"message\":{\"model\":\"deepseek\",\"n\":9007199254740993}}\r\n\r\n"
	labeledFrame := string(relabelSSEModel([]byte(frame), customAlias))
	if !strings.HasPrefix(labeledFrame, "id: keep\r\nretry: 2000\r\n: comment\r\nevent: message_start\r\n") || !strings.Contains(labeledFrame, `"model":"claude-opencrabs"`) || !strings.Contains(labeledFrame, "9007199254740993") || !strings.HasSuffix(labeledFrame, "\r\n\r\n") {
		t.Fatal(labeledFrame)
	}
	headerOnly := "event: message_start\ndata: {\"message\":{\"model\":\"deepseek\"}}\n\n"
	if labeled := string(relabelSSEModel([]byte(headerOnly), customAlias)); !strings.Contains(labeled, `"model":"claude-opencrabs"`) {
		t.Fatal(labeled)
	}
	for _, frame := range []string{"event: future\ndata: {\"type\":\"future\",\"model\":\"keep\"}\n\n", "data: {\"type\":\"error\",\"error\":{\"message\":\"keep\"}}\n\n", "data: {\"type\":\"response.failed\",\"response\":{\"model\":\"keep\"}}\n\n", "data: [DONE]\n\n"} {
		if got := string(relabelSSEModel([]byte(frame), customAlias)); got != frame {
			t.Fatal(got)
		}
	}
}

func TestAliasesListedForAvailableTargetsWithoutPollutingCache(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"deepseek-v4.1-flash","object":"model","context_window":200000,"future_integer":9007199254740993},{"id":"shadowed","object":"model"}],"future":{"keep":true}}`)
	})
	g.cfg.Models.Aliases = map[string]string{customAlias: "deepseek-v4.1-flash", "shadowed": "deepseek-v4.1-flash", "missing": "nonexistent"}
	if err := g.RefreshModels(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer "+localKey)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "9007199254740993") {
		t.Fatal(w.Body.String())
	}
	var listing struct {
		Data []struct {
			ID     string `json:"id"`
			Target string `json:"alias_for"`
			Window int    `json:"context_window"`
		}
	}
	_ = json.Unmarshal(w.Body.Bytes(), &listing)
	if len(listing.Data) != 4 {
		t.Fatal(w.Body.String())
	}
	for _, entry := range listing.Data {
		if entry.ID == g.cfg.TTS.Model {
			continue
		}
		if entry.ID != "deepseek-v4.1-flash" && (entry.Target != "deepseek-v4.1-flash" || entry.Window != 200000) {
			t.Fatal(entry)
		}
	}
	cache, _ := os.ReadFile(filepath.Join(g.cfg.DataDir, "models.json"))
	if bytes.Contains(cache, []byte(customAlias)) || bytes.Contains(cache, []byte("alias_for")) {
		t.Fatal("aliases persisted into upstream cache")
	}
	reloaded := New(g.cfg, g.up)
	if reloaded.models.Source != "cache" || !bytes.Equal(reloaded.clientModels(reloaded.models.Data), w.Body.Bytes()) {
		t.Fatal("aliases missing or duplicated after cache reload")
	}
}

func TestAliasDefaultIsListedFromFallback(t *testing.T) {
	c := config.Defaults()
	c.DefaultModel = customAlias
	c.ServerKeys = []string{localKey}
	c.DataDir = t.TempDir()
	c.Models.Aliases = map[string]string{customAlias: "deepseek-v4.1-flash"}
	g := New(c, upstream.New(c))
	if !bytes.Contains(g.clientModels(g.models.Data), []byte(`"alias_for":"deepseek-v4.1-flash"`)) {
		t.Fatal(string(g.models.Data))
	}
}

func TestAliasAuxiliaryRoutesAndErrors(t *testing.T) {
	for _, path := range []string{"/v1/messages/count_tokens", "/v1/images/generations"} {
		t.Run(path, func(t *testing.T) {
			const response = `{"input_tokens":123,"future":9007199254740993}`
			g := setup(t, func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				_ = json.NewDecoder(r.Body).Decode(&body)
				if string(body["model"]) != `"deepseek-v4.1-flash"` || r.URL.Path != path {
					t.Error(r.URL.Path, string(body["model"]))
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, response)
			})
			g.cfg.ProtocolMode = "native"
			g.cfg.Models.Aliases = map[string]string{customAlias: "deepseek-v4.1-flash"}
			w := call(g, path, `{"model":"claude-opencrabs","prompt":"hi","messages":[]}`, localKey)
			if w.Code != 200 || w.Body.String() != response {
				t.Fatal(w.Body.String())
			}
		})
	}
	const errBody = `{"type":"error","error":{"message":"upstream-model-rejected"},"model":"deepseek-v4.1-flash"}`
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "10")
		w.WriteHeader(429)
		_, _ = io.WriteString(w, errBody)
	})
	g.cfg.ProtocolMode = "native"
	g.cfg.Models.Aliases = map[string]string{customAlias: "deepseek-v4.1-flash"}
	w := call(g, "/v1/messages", `{"model":"claude-opencrabs","messages":[]}`, localKey)
	if w.Code != 429 || w.Body.String() != errBody || w.Header().Get("Retry-After") != "10" {
		t.Fatal(w.Code, w.Body.String())
	}
}
