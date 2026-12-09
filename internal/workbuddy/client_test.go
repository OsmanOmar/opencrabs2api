package workbuddy

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"opencrabs2api/internal/config"
)

func newTestClient(t *testing.T, endpoint string, tune func(*config.TTSConfig)) *Client {
	t.Helper()
	auth := filepath.Join(t.TempDir(), "auth.info")
	raw := `{"auth":{"accessToken":"test-token","expiresAt":4102444800000},"account":{"uid":"user-1"}}`
	if err := os.WriteFile(auth, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.TTSConfig{
		Enabled: true, Endpoint: endpoint, AuthFile: auth,
		Model: "hunyuan-tts-2.5", Voice: "f191_female_cn_tts2.5_flash",
		SampleRate: 24000, Sanitize: true, MaxInputRunes: 5000, ChunkRunes: 100,
		MaxConcurrent: 1, TimeoutSeconds: 10,
	}
	if tune != nil {
		tune(&cfg)
	}
	return New(cfg)
}

func speechServer(t *testing.T, payload []byte, calls *atomic.Int32, inspect func(*http.Request, map[string]any)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("X-Conversation-ID") == "" || r.Header.Get("X-Request-ID") == "" {
			t.Errorf("missing conversation headers")
		}
		if r.Header.Get("X-User-Id") != "user-1" {
			t.Errorf("X-User-Id = %q", r.Header.Get("X-User-Id"))
		}
		if r.Header.Get("X-IDE-Type") != "WorkBuddy" {
			t.Errorf("X-IDE-Type = %q", r.Header.Get("X-IDE-Type"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if inspect != nil {
			inspect(r, body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		event, _ := json.Marshal(map[string]any{
			"type":  "speech.audio.delta",
			"audio": map[string]any{"data": base64.StdEncoding.EncodeToString(payload)},
		})
		fmt.Fprintf(w, "data: %s\n\n", event)
		fmt.Fprint(w, "data: {\"type\":\"speech.audio.done\"}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

func TestSynthesizeMP3(t *testing.T) {
	var calls atomic.Int32
	server := speechServer(t, []byte("MP3DATA"), &calls, func(_ *http.Request, body map[string]any) {
		speech := body["speech"].(map[string]any)
		if speech["input"] != "标题。正文。" {
			t.Errorf("input = %q", speech["input"])
		}
		if speech["voice"] != "f191_female_cn_tts2.5_flash" {
			t.Errorf("voice = %q", speech["voice"])
		}
		if speech["response_format"] != "mp3" {
			t.Errorf("format = %q", speech["response_format"])
		}
		if body["model"] != "hunyuan-tts-2.5" {
			t.Errorf("model = %q", body["model"])
		}
	})
	defer server.Close()
	result, err := newTestClient(t, server.URL, nil).Synthesize(context.Background(), "# 标题\n**正文**", "mp3")
	if err != nil {
		t.Fatal(err)
	}
	if string(result.Audio) != "MP3DATA" {
		t.Fatalf("audio = %q", result.Audio)
	}
	if result.Chunks != 1 || calls.Load() != 1 {
		t.Fatalf("chunks = %d, calls = %d", result.Chunks, calls.Load())
	}
}

func TestSynthesizeChunks(t *testing.T) {
	var calls atomic.Int32
	server := speechServer(t, []byte("abc"), &calls, nil)
	defer server.Close()
	text := strings.Repeat("这是第一句话。", 30)
	result, err := newTestClient(t, server.URL, nil).Synthesize(context.Background(), text, "mp3")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() < 2 {
		t.Fatalf("expected multiple upstream calls, got %d", calls.Load())
	}
	if len(result.Audio) != int(calls.Load())*3 {
		t.Fatalf("audio length = %d, calls = %d", len(result.Audio), calls.Load())
	}
}

func TestSynthesizeWAV(t *testing.T) {
	var calls atomic.Int32
	server := speechServer(t, []byte{1, 2, 3, 4}, &calls, func(_ *http.Request, body map[string]any) {
		speech := body["speech"].(map[string]any)
		if speech["response_format"] != "pcm" {
			t.Errorf("format = %q", speech["response_format"])
		}
	})
	defer server.Close()
	result, err := newTestClient(t, server.URL, nil).Synthesize(context.Background(), "测试", "wav")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Audio) != 48 || string(result.Audio[:4]) != "RIFF" || string(result.Audio[8:12]) != "WAVE" {
		t.Fatalf("bad wav header: %x", result.Audio[:12])
	}
	if got := binary.LittleEndian.Uint32(result.Audio[24:28]); got != 24000 {
		t.Fatalf("sample rate = %d", got)
	}
	if got := binary.LittleEndian.Uint32(result.Audio[40:44]); got != 4 {
		t.Fatalf("data size = %d", got)
	}
}

func TestUpstreamError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"code":500,"msg":"get voice config failed"}`)
	}))
	defer server.Close()
	_, err := newTestClient(t, server.URL, nil).Synthesize(context.Background(), "测试", "mp3")
	var upstream *Error
	if !errors.As(err, &upstream) || upstream.Status != 500 {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "get voice config failed") {
		t.Fatalf("err = %v", err)
	}
}

func TestExpiredAuth(t *testing.T) {
	auth := filepath.Join(t.TempDir(), "auth.info")
	if err := os.WriteFile(auth, []byte(`{"auth":{"accessToken":"x","expiresAt":1000}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	client := New(config.TTSConfig{Enabled: true, Endpoint: "http://127.0.0.1:1", AuthFile: auth, Model: "m", Voice: "v", SampleRate: 24000, MaxInputRunes: 100, ChunkRunes: 100, MaxConcurrent: 1, TimeoutSeconds: 5})
	_, err := client.Synthesize(context.Background(), "测试", "mp3")
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("err = %v", err)
	}
}

func TestTrimMP3(t *testing.T) {
	frame := make([]byte, 96)
	copy(frame, []byte{0xFF, 0xF3, 0x44, 0xC4}) // MPEG2 Layer III, 32 kbps, 24 kHz
	data := append(append([]byte{}, frame...), frame...)
	data = append(data, make([]byte, 90)...) // incomplete trailing frame
	if got := trimMP3(data); len(got) != 192 {
		t.Fatalf("trimMP3 length = %d, want 192", len(got))
	}
	id3 := append([]byte("ID3"), 3, 0, 0, 0, 0, 0, 10)
	id3 = append(id3, make([]byte, 10)...)
	tagged := append(append([]byte{}, id3...), data...)
	if got := trimMP3(tagged); len(got) != 192 {
		t.Fatalf("trimMP3 with ID3 length = %d, want 192", len(got))
	}
}

func TestDisabled(t *testing.T) {
	client := New(config.TTSConfig{Enabled: false})
	if _, err := client.Synthesize(context.Background(), "测试", "mp3"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("err = %v", err)
	}
}
