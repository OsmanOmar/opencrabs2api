package gateway

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestReadAloudStreamsPCM(t *testing.T) {
	for _, tc := range []struct {
		query    string
		wantRate float64
	}{
		{query: "output_format=pcm_24000&voice=buttery&tts_speed=1.00&client_platform=artifact", wantRate: 24000},
		{query: "output_format=pcm_16000&voice=buttery&tts_speed=1.00&client_platform=desktop", wantRate: 16000},
		{query: "voice=buttery", wantRate: 24000},
	} {
		t.Run(tc.query, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode: %v", err)
				}
				speech := body["speech"].(map[string]any)
				if speech["input"] != "你好。" {
					t.Errorf("input = %q", speech["input"])
				}
				if speech["sample_rate"] != tc.wantRate {
					t.Errorf("sample_rate = %v, want %v", speech["sample_rate"], tc.wantRate)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				event, _ := json.Marshal(map[string]any{
					"type":  "speech.audio.delta",
					"audio": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte("PCM!"))},
				})
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", event)
			}))
			defer server.Close()
			g, _ := testGateway(t, server.URL)
			ts := httptest.NewServer(g)
			defer ts.Close()

			url := "ws" + strings.TrimPrefix(ts.URL, "http") + readAloudPath + "?" + tc.query
			conn, _, err := websocket.DefaultDialer.Dial(url, nil)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))

			for _, msg := range []string{
				`{"type":"text_chunk","text":"你好。"}`,
				`{"type":"keep_alive"}`,
				`{"type":"close_stream"}`,
			} {
				if err := conn.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
					t.Fatalf("write %s: %v", msg, err)
				}
			}

			var audio []byte
			for {
				kind, data, err := conn.ReadMessage()
				if err != nil {
					t.Fatalf("read: %v", err)
				}
				if kind == websocket.BinaryMessage {
					audio = append(audio, data...)
					continue
				}
				var frame map[string]any
				if err := json.Unmarshal(data, &frame); err != nil {
					t.Fatalf("frame %q: %v", data, err)
				}
				if frame["type"] != "SpeechComplete" {
					t.Fatalf("unexpected frame %v", frame)
				}
				break
			}
			if string(audio) != "PCM!" {
				t.Fatalf("audio = %q", audio)
			}
		})
	}
}

func TestReadAloudFinalizedAndGrowingInput(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		finalized   bool
	}{
		{"whole document", "", true},
		{"growing input", "", false},
		{"interactive document", "?latency=interactive", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const lead = "开头。"
			first := lead + strings.Repeat("树", readAloudFlushRunes) + "。"
			last := "第二段。"
			var calls atomic.Int32
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Speech struct{ Input string } }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				call := calls.Add(1)
				if tc.finalized && tc.query == "" && body.Speech.Input != first+last {
					t.Errorf("finalized request contains %d runes", len([]rune(body.Speech.Input)))
				}
				if tc.query != "" && call == 1 && body.Speech.Input != lead {
					t.Errorf("interactive first request = %q, want %q", body.Speech.Input, lead)
				}
				fmt.Fprint(w, "data: {\"type\":\"speech.audio.delta\",\"audio\":{\"data\":\"QUE=\"}}\n\n")
				w.(http.Flusher).Flush()
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer server.Close()
			g, _ := testGateway(t, server.URL)
			ts := httptest.NewServer(g)
			defer ts.Close()
			conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+readAloudPath+tc.query, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			defer close(release)
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			send := func(kind, txt string) {
				t.Helper()
				if err := conn.WriteJSON(readAloudClientMessage{Type: kind, Text: txt}); err != nil {
					t.Fatal(err)
				}
			}
			send("text_chunk", first)
			if tc.finalized {
				send("text_chunk", last)
				send("close_stream", "")
			}
			kind, data, err := conn.ReadMessage()
			if err != nil || kind != websocket.BinaryMessage || string(data) != "AA" {
				t.Fatalf("first audio = %q, kind = %d, err = %v", data, kind, err)
			}
			if tc.finalized && tc.query == "" && calls.Load() != 1 {
				t.Errorf("finalized request count = %d", calls.Load())
			}
		})
	}
}

func TestReadAloudResumesSameChunkAfterQuota(t *testing.T) {
	t.Parallel()
	first := strings.Repeat("一", 99) + "。"
	last := strings.Repeat("云", 70) + "。"
	inputs := make(chan string, 8)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Speech struct{ Input string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		inputs <- body.Speech.Input
		var pcm string
		switch calls.Add(1) {
		case 1, 3:
			http.Error(w, "quota unavailable", http.StatusTooManyRequests)
			return
		case 2:
			pcm = "AA"
		case 4:
			pcm = "BB"
		default:
			t.Error("unexpected upstream attempt")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, "data: {\"type\":\"speech.audio.delta\",\"audio\":{\"data\":%q}}\n\ndata: [DONE]\n\n", base64.StdEncoding.EncodeToString([]byte(pcm)))
	}))
	defer server.Close()
	g, _ := testGateway(t, server.URL)
	g.cfg.TTS.MaxInputRunes = 100
	ts := httptest.NewServer(g)
	defer ts.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+readAloudPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(25 * time.Second))
	if err := conn.WriteJSON(readAloudClientMessage{Type: "text_chunk", Text: first + last}); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteJSON(readAloudClientMessage{Type: "close_stream"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AA", "BB"} {
		kind, data, err := conn.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage || string(data) != want {
			t.Fatalf("got %q (%d, %v), want PCM %q", data, kind, err, want)
		}
	}
	var terminal readAloudCompleteFrame
	if err := conn.ReadJSON(&terminal); err != nil || terminal.Type != "SpeechComplete" {
		t.Fatalf("terminal = %+v, err = %v", terminal, err)
	}
	var got []string
	for len(inputs) > 0 {
		got = append(got, <-inputs)
	}
	if !slices.Equal(got, []string{first, first, last, last}) {
		t.Fatalf("upstream attempts = %q", got)
	}
}

func TestReadAloudReportsSynthesisError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"boom"}}`, http.StatusBadGateway)
	}))
	defer server.Close()
	g, _ := testGateway(t, server.URL)
	ts := httptest.NewServer(g)
	defer ts.Close()

	url := "ws" + strings.TrimPrefix(ts.URL, "http") + readAloudPath + "?output_format=pcm_24000"
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))

	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"text_chunk","text":"你好。"}`)); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"close_stream"}`)); err != nil {
		t.Fatal(err)
	}
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var frame map[string]any
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("frame %q: %v", data, err)
	}
	if frame["type"] != "SpeechError" || frame["message"] == "" {
		t.Fatalf("unexpected frame %v", frame)
	}
}

func TestReadAloudSkipsUnspeakableChunk(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected upstream TTS call for unspeakable markdown divider")
	}))
	defer server.Close()
	g, _ := testGateway(t, server.URL)
	ts := httptest.NewServer(g)
	defer ts.Close()

	url := "ws" + strings.TrimPrefix(ts.URL, "http") + readAloudPath + "?output_format=pcm_16000"
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))

	for _, msg := range []string{
		`{"type":"text_chunk","text":"---"}`,
		`{"type":"close_stream"}`,
	} {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var frame map[string]any
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("frame %q: %v", data, err)
	}
	if frame["type"] != "SpeechComplete" {
		t.Fatalf("unexpected frame %v", frame)
	}
}

func TestReadAloudCleanCloseWithKeepAliveDuringSynthesis(t *testing.T) {
	synthStarted := make(chan struct{})
	releaseSynth := make(chan struct{})
	wantPCM := make([]byte, 32*1024+1234) // spans >1 frame, 16000Hz*2 = ~1062ms
	for i := range wantPCM {
		wantPCM[i] = byte(i)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(synthStarted)
		<-releaseSynth
		w.Header().Set("Content-Type", "text/event-stream")
		event, _ := json.Marshal(map[string]any{
			"type":  "speech.audio.delta",
			"audio": map[string]any{"data": base64.StdEncoding.EncodeToString(wantPCM)},
		})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", event)
	}))
	defer server.Close()
	g, _ := testGateway(t, server.URL)
	ts := httptest.NewServer(g)
	defer ts.Close()

	url := "ws" + strings.TrimPrefix(ts.URL, "http") + readAloudPath + "?output_format=pcm_16000"
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))

	for _, msg := range []string{
		`{"type":"text_chunk","text":"你好，请朗读完整一段测试文本。"}`,
		`{"type":"close_stream"}`,
	} {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}

	<-synthStarted
	// Send keep_alive frames while synthesis is blocked; without concurrent
	// draining on the server these sit unread in the kernel recv buffer and
	// trigger TCP RST / WebSocket 1006 on Windows when the server closes.
	for range 3 {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"keep_alive"}`)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(releaseSynth)

	var gotAudio []byte
	var gotComplete map[string]any
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			var ce *websocket.CloseError
			if !errors.As(err, &ce) || ce.Code != websocket.CloseNormalClosure {
				t.Fatalf("close err = %v, want CloseNormalClosure", err)
			}
			break
		}
		if kind == websocket.BinaryMessage {
			gotAudio = append(gotAudio, data...)
			continue
		}
		if err := json.Unmarshal(data, &gotComplete); err != nil {
			t.Fatalf("decode text frame %q: %v", data, err)
		}
	}

	if len(gotAudio) != len(wantPCM) {
		t.Fatalf("audio len = %d, want %d", len(gotAudio), len(wantPCM))
	}
	if gotComplete["type"] != "SpeechComplete" {
		t.Fatalf("complete frame = %v", gotComplete)
	}
	wantMs := float64(int64(len(wantPCM)) * 1000 / int64(16000*2))
	if gotComplete["audio_sent_ms"] != wantMs {
		t.Fatalf("audio_sent_ms = %v, want %v", gotComplete["audio_sent_ms"], wantMs)
	}
}
