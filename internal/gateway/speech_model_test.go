package gateway

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"opencrabs2api/internal/protocol"
)

type testGeminiSpeech struct{ calls chan []string }

func (s testGeminiSpeech) PCM(_ context.Context, model, voice, instructions, text string) ([]byte, error) {
	s.calls <- []string{model, voice, instructions, text}
	return make([]byte, 4800), nil
}
func (s testGeminiSpeech) PCMWithUsage(ctx context.Context, model, voice, instructions, text string) ([]byte, *protocol.Usage, error) {
	b, err := s.PCM(ctx, model, voice, instructions, text)
	return b, &protocol.Usage{Input: 3, Output: 5, Total: 8}, err
}

func TestSpeechSelectsRequestedModel(t *testing.T) {
	g, key := testGateway(t, "http://127.0.0.1:1")
	synth := testGeminiSpeech{make(chan []string, 3)}
	g.googleSpeech = synth
	for _, model := range []string{"gemini-3.8-flash-lite-tts", "gemini-2.5-flash-preview-tts"} {
		req := fmt.Sprintf(`{"model":%q,"voice":"nova","instructions":"gently","input":"exact text","response_format":"wav"}`, model)
		rec := call(g, "/v1/audio/speech", req, key)
		if rec.Code != 200 || rec.Header().Get("X-TTS-Model") != model || !bytes.HasPrefix(rec.Body.Bytes(), []byte("RIFF")) {
			t.Fatalf("response %d headers %v", rec.Code, rec.Header())
		}
		got := <-synth.calls
		if strings.Join(got, "|") != model+"|Zephyr|gently|exact text" {
			t.Fatal(got)
		}
	}
	rec := call(g, "/v1/audio/speech", `{"model":"nonexistent","voice":"alloy","input":"hello"}`, key)
	if rec.Code != 400 || len(synth.calls) > 0 {
		t.Fatalf("unknown model status %d", rec.Code)
	}
}

func TestReadAloudUsesGeminiDefaultAndRequestedRate(t *testing.T) {
	g, _ := testGateway(t, "http://127.0.0.1:1")
	g.cfg.TTS.ReadAloudModel = "gemini-3.8-flash-lite-tts"
	synth := testGeminiSpeech{make(chan []string, 1)}
	g.googleSpeech = synth
	ts := httptest.NewServer(g)
	defer ts.Close()
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + readAloudPath + "?output_format=pcm_16000"
	conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Origin": []string{"app://localhost"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err = conn.WriteJSON(readAloudClientMessage{Type: "text_chunk", Text: "你好。"}); err != nil {
		t.Fatal(err)
	}
	if err = conn.WriteJSON(readAloudClientMessage{Type: "close_stream"}); err != nil {
		t.Fatal(err)
	}
	kind, data, err := conn.ReadMessage()
	if err != nil || kind != websocket.BinaryMessage || len(data) != 3200 {
		t.Fatalf("kind=%d bytes=%d error=%v", kind, len(data), err)
	}
	var end readAloudCompleteFrame
	if err = conn.ReadJSON(&end); err != nil || end.Type != "SpeechComplete" || end.AudioSentMs != 100 {
		t.Fatalf("end=%v err=%v", end, err)
	}
	if got := <-synth.calls; got[0] != g.cfg.TTS.ReadAloudModel || got[1] != "Kore" || got[3] != "你好。" {
		t.Fatal(got)
	}
}
