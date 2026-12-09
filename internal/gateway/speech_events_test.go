package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"opencrabs2api/internal/protocol"
)

func TestSpeechEventsPreserveAudioAndUsage(t *testing.T) {
	original := make([]byte, 2*speechEventChunkSize+5)
	for i := range original {
		original[i] = byte(i)
	}
	w := httptest.NewRecorder()
	w.Header().Set("Content-Length", "99")
	usage := &protocol.Usage{Input: 3, Output: 6, Total: 9}
	if err := writeSpeechEvents(w, original, usage); err != nil {
		t.Fatal(err)
	}
	if h := w.Result().Header; h.Get("Content-Type") != "text/event-stream" || h.Get("Content-Length") != "" || !w.Flushed {
		t.Fatalf("headers = %v, flushed = %t", h, w.Flushed)
	}
	frames := strings.Split(strings.TrimSuffix(w.Body.String(), "\n\n"), "\n\n")
	if len(frames) != 4 {
		t.Fatalf("frame count = %d, want 4", len(frames))
	}
	var encoded strings.Builder
	for i, frame := range frames {
		event, data, ok := strings.Cut(frame, "\ndata: ")
		var item struct {
			Type  string
			Audio string
			Usage map[string]int
		}
		if !ok || json.Unmarshal([]byte(data), &item) != nil || event != "event: "+item.Type {
			t.Fatalf("malformed frame %d", i)
		}
		if i == len(frames)-1 {
			if item.Type != "speech.audio.done" || item.Usage["input_tokens"] != 3 || item.Usage["output_tokens"] != 6 || item.Usage["total_tokens"] != 9 {
				t.Fatalf("unexpected terminal frame: %s", frame)
			}
			continue
		}
		decoded, err := base64.StdEncoding.DecodeString(item.Audio)
		if err != nil || item.Type != "speech.audio.delta" || len(decoded) == 0 || len(decoded) > speechEventChunkSize {
			t.Fatalf("invalid chunk %d: %v", i, err)
		}
		encoded.WriteString(item.Audio)
	}
	restored, err := base64.StdEncoding.DecodeString(encoded.String())
	if err != nil || !bytes.Equal(restored, original) {
		t.Fatal("joining the deltas did not reproduce the encoded audio")
	}
}

type failedSpeechFlush struct{ *httptest.ResponseRecorder }

func (w failedSpeechFlush) FlushError() error { return errors.New("client disconnected") }

func TestSpeechEventsStopOnDisconnectOrMissingUsage(t *testing.T) {
	w := failedSpeechFlush{httptest.NewRecorder()}
	if err := writeSpeechEvents(w, []byte("audio"), nil); err == nil || w.Body.Len() != 0 {
		t.Fatalf("missing usage produced an event, err = %v", err)
	}
	usage := &protocol.Usage{Input: 1, Output: 1, Total: 2}
	if err := writeSpeechEvents(w, make([]byte, 2*speechEventChunkSize), usage); err == nil {
		t.Fatal("ignored flush failure")
	}
	if strings.Count(w.Body.String(), "event: speech.audio.delta") != 1 || strings.Contains(w.Body.String(), "speech.audio.done") {
		t.Fatal("kept writing after disconnect")
	}
}
