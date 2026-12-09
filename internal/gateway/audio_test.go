package gateway

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opencrabs2api/internal/config"
	"opencrabs2api/internal/upstream"
)

func testGateway(t *testing.T, endpoint string) (*Gateway, string) {
	t.Helper()
	auth := filepath.Join(t.TempDir(), "auth.info")
	raw := `{"auth":{"accessToken":"test-token","expiresAt":4102444800000},"account":{"uid":"user-1"}}`
	if err := os.WriteFile(auth, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.ServerKeys = []string{"sk-test-0123456789abcdef"}
	cfg.DataDir = t.TempDir()
	cfg.TTS.Endpoint = endpoint
	cfg.TTS.AuthFile = auth
	cfg.TTS.Proxy = ""
	cfg.TTS.MaxInputRunes = 1000
	cfg.TTS.ChunkRunes = 100
	cfg.TTS.MaxConcurrent = 1
	cfg.TTS.TimeoutSeconds = 5
	return New(cfg, upstream.New(cfg)), cfg.ServerKeys[0]
}

func TestAudioSpeechRoute(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		speech := body["speech"].(map[string]any)
		if speech["input"] != "标题。" {
			t.Errorf("input = %q", speech["input"])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		event, _ := json.Marshal(map[string]any{
			"type":  "speech.audio.delta",
			"audio": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte("MP3DATA"))},
		})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", event)
	}))
	defer server.Close()
	g, key := testGateway(t, server.URL)
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(`{"model":"hunyuan-tts-2.5","input":"# 标题","voice":"alloy","response_format":"mp3"}`))
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "audio/mpeg" {
		t.Fatalf("content-type = %q", got)
	}
	if got := rec.Header().Get("X-TTS-Voice"); got != "f191_female_cn_tts2.5_flash" {
		t.Fatalf("voice header = %q", got)
	}
	if rec.Body.String() != "MP3DATA" {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestAudioSpeechRejectsUnknownFormat(t *testing.T) {
	g, key := testGateway(t, "http://127.0.0.1:1")
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(`{"model":"hunyuan-tts-2.5","input":"测试","voice":"alloy","response_format":"zip"}`))
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "response_format") {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestAudioSpeechRequiresLocalKey(t *testing.T) {
	g, _ := testGateway(t, "http://127.0.0.1:1")
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(`{"input":"测试"}`))
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("status = %d", rec.Code)
	}
}
