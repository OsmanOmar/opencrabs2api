package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Replace only the transport. Request construction and redirect handling stay
// identical to production, and no test reads an account key or opens a socket.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newTestClient(t *testing.T, trip roundTripFunc) *Client {
	t.Helper()
	file := filepath.Join(t.TempDir(), "test-key")
	if err := os.WriteFile(file, []byte("test-key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := New("", file, 1)
	c.http.Transport = trip
	return c
}

func reply(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestPCMModelSchemas(t *testing.T) {
	const text = "你好，世界。"
	const style = "Slow and clear"
	for _, model := range []string{"gemini-3.8-flash-lite-tts", "gemini-3.8-flash-tts", "gemini-3.1-flash-tts-preview", "gemini-2.5-flash-preview-tts", "gemini-2.5-pro-preview-tts"} {
		t.Run(model, func(t *testing.T) {
			c := newTestClient(t, func(req *http.Request) (*http.Response, error) {
				if req.Method != "POST" || req.URL.String() != apiBase+model+":generateContent" || req.Header.Get("x-goog-api-key") != "test-key" {
					t.Fatalf("unexpected destination or credentials")
				}
				var payload struct {
					Contents []struct {
						Role  string
						Parts []map[string]any
					}
					GenerationConfig struct {
						ResponseModalities []string
						ResponseFormat     map[string]any
						SpeechConfig       struct{ VoiceConfig map[string]any }
					}
				}
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				if len(payload.Contents) != 1 || payload.Contents[0].Role != "user" || len(payload.Contents[0].Parts) != 1 || !reflect.DeepEqual(payload.GenerationConfig.ResponseModalities, []string{"AUDIO"}) {
					t.Fatal("incorrect speech contents or modalities")
				}
				part := payload.Contents[0].Parts[0]
				voice := payload.GenerationConfig.SpeechConfig.VoiceConfig
				if strings.HasPrefix(model, "gemini-3.8") {
					wantFormat := map[string]any{"audio": map[string]any{"mimeType": "AUDIO_L16", "sampleRate": float64(24000)}}
					if part["text"] != text || !reflect.DeepEqual(part["speech_metadata"], map[string]any{"style": style}) || !reflect.DeepEqual(voice, map[string]any{"voice": "Puck"}) || !reflect.DeepEqual(payload.GenerationConfig.ResponseFormat, wantFormat) {
						t.Fatalf("incorrect 3.8 transcript, format, voice or style")
					}
				} else {
					prompt, ok := part["text"].(string)
					wantVoice := map[string]any{"prebuiltVoiceConfig": map[string]any{"voiceName": "Puck"}}
					if !ok || !strings.HasSuffix(prompt, text) || !strings.Contains(prompt, style) || part["speech_metadata"] != nil || payload.GenerationConfig.ResponseFormat != nil || !reflect.DeepEqual(voice, wantVoice) {
						t.Fatalf("incorrect legacy transcript, format, voice or style")
					}
				}
				return reply(200, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"inlineData":{"mimeType":"audio/l16;rate=24000;channels=1","data":"AAE="}},{"inlineData":{"mimeType":"audio/L16;codec=pcm;rate=24000","data":"AgM="}}]}}]}`), nil
			})
			got, err := c.PCM(context.Background(), model, "Puck", style, text)
			if err != nil || !bytes.Equal(got, []byte{0, 1, 2, 3}) {
				t.Fatalf("PCM = %x, error = %v", got, err)
			}
		})
	}
}

func TestDecodeRejectsIncompleteSpeech(t *testing.T) {
	for _, payload := range []string{
		`{"candidates":[]}`,
		`{"promptFeedback":{"blockReason":"SAFETY"}}`,
		`{"candidates":[{"finishReason":"MAX_TOKENS","content":{"parts":[{"inlineData":{"mimeType":"audio/l16","data":"AAA="}}]}}]}`,
		`{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"no audio"}]}}]}`,
		`{"candidates":[{"finishReason":"STOP","content":{"parts":[{"inlineData":{"mimeType":"audio/wav","data":"AAA="}}]}}]}`,
		`{"candidates":[{"finishReason":"STOP","content":{"parts":[{"inlineData":{"mimeType":"audio/l16;rate=8000","data":"AAA="}}]}}]}`,
		`{"candidates":[{"finishReason":"STOP","content":{"parts":[{"inlineData":{"mimeType":"audio/l16;channels=2","data":"AAA="}}]}}]}`,
		`{"candidates":[{"finishReason":"STOP","content":{"parts":[{"inlineData":{"mimeType":"audio/l16","data":"AA=="}}]}}]}`,
		`{"candidates":[{"finishReason":"STOP","content":{"parts":[{"inlineData":{"mimeType":"audio/l16","data":"invalid*"}}]}}]}`,
		`{"candidates":`,
	} {
		if pcm, _, err := decodeClip([]byte(payload)); len(pcm) != 0 || err == nil {
			t.Fatalf("expected failure, got PCM %x for %s", pcm, payload)
		}
	}
}

func TestPCMWithUsage(t *testing.T) {
	const clip = `"candidates":[{"finishReason":"STOP","content":{"parts":[{"inlineData":{"mimeType":"audio/l16","data":"AAE="}}]}}]`
	for _, tc := range []struct {
		name string
		meta string
		want bool
	}{
		{"reported", `{"promptTokenCount":7,"toolUsePromptTokenCount":1,"candidatesTokenCount":20,"thoughtsTokenCount":3,"totalTokenCount":31}`, true},
		{"missing", "null", false},
		{"partial", `{"promptTokenCount":7,"totalTokenCount":31}`, false},
		{"inconsistent", `{"promptTokenCount":7,"candidatesTokenCount":20,"totalTokenCount":1}`, false},
		{"invalid", `{"promptTokenCount":"unknown"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, func(*http.Request) (*http.Response, error) {
				return reply(200, "{"+clip+`,"usageMetadata":`+tc.meta+"}"), nil
			})
			pcm, usage, err := c.PCMWithUsage(context.Background(), "gemini-3.8-flash-tts", "Kore", "", "Hello")
			if err != nil || !bytes.Equal(pcm, []byte{0, 1}) || (usage != nil) != tc.want {
				t.Fatalf("pcm %x, usage %+v, error %v", pcm, usage, err)
			}
			if usage != nil && (usage.Input != 8 || usage.Output != 23 || usage.Total != 31 || usage.Reasoning != 3) {
				t.Fatalf("usage %+v", usage)
			}
		})
	}
}

func TestGeminiQuotaAndKeyRedaction(t *testing.T) {
	resp := reply(429, `{"error":{"message":"key test-key exceeded quota","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"2.25s"}]}}`)
	c := newTestClient(t, func(*http.Request) (*http.Response, error) { return resp, nil })
	_, err := c.PCM(context.Background(), "gemini-3.8-flash-tts", "Kore", "", "hello")
	var e *Error
	if !errors.As(err, &e) || e.Status != 429 || e.RetryAfter != "3" || strings.Contains(e.Error(), "test-key") {
		t.Fatalf("unexpected quota error = %v", err)
	}
	resp = reply(429, `{"error":{"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"1s"}]}}`)
	resp.Header.Set("Retry-After", "30")
	_, err = c.PCM(context.Background(), "gemini-3.8-flash-tts", "", "", "hello")
	if !errors.As(err, &e) || e.RetryAfter != "30" {
		t.Fatalf("unexpected Retry-After = %v", err)
	}
}

func TestEndpointAndKeyStayLocal(t *testing.T) {
	calls := 0
	c := newTestClient(t, func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Host != "generativelanguage.googleapis.com" {
			t.Fatal("API key sent to redirect location")
		}
		res := reply(http.StatusTemporaryRedirect, "")
		res.Header.Set("Location", "https://example.invalid/redirect")
		return res, nil
	})
	if _, err := c.PCM(context.Background(), "../other", "", "", "hello"); err == nil || calls != 0 {
		t.Fatal("accepted invalid model")
	}
	_, err := c.PCM(context.Background(), "gemini-3.8-flash-tts", "", "", "hello")
	var status *Error
	if !errors.As(err, &status) || status.Status != http.StatusTemporaryRedirect || calls != 1 {
		t.Fatalf("unexpected redirect handling: calls %d, error %v", calls, err)
	}
	if err := os.Remove(c.keyFile); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PCM(context.Background(), "gemini-3.8-flash-tts", "", "", "hello"); !errors.Is(err, ErrKeyUnavailable) || calls != 1 {
		t.Fatal("unreadable key was not rejected")
	}
}
