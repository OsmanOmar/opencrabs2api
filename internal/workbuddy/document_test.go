package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestStreamDocumentDelivers1948CharactersAsOneRequest(t *testing.T) {
	prefix := "第一段：请保留两个空格  和标点。\n\n第二段……"
	text := prefix + strings.Repeat("文", 1948-utf8.RuneCountInString(prefix))
	var requests atomic.Int32
	received := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var body struct{ Speech struct{ Input string } }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Speech.Input != text {
			t.Errorf("document lost formatting or was split; runes=%d, err=%v", utf8.RuneCountInString(body.Speech.Input), err)
		}
		writePCMDelta(w, []byte("aa"))
		w.(http.Flusher).Flush()
		select {
		case <-received:
		case <-r.Context().Done():
			return
		}
		writePCMDelta(w, []byte("bb"))
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var pcm strings.Builder
	err := newTestClient(t, s.URL, nil).StreamPCMDocument(ctx, text, 16000, func(data []byte) error {
		if pcm.Len() == 0 {
			close(received)
		}
		pcm.Write(data)
		return nil
	})
	if err != nil || pcm.String() != "aabb" || requests.Load() != 1 {
		t.Fatalf("PCM %q, requests %d, err %v", pcm.String(), requests.Load(), err)
	}
}

func TestStreamDocumentFallsBackOnlyOn413(t *testing.T) {
	text := strings.Repeat("文", 200) + "。"
	for _, status := range []int{400, 403, 413, 429} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var requests atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Speech struct{ Input string } }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if requests.Add(1) == 1 || body.Speech.Input == text {
					w.Header().Set("Retry-After", "3600")
					http.Error(w, "rejected", status)
					return
				}
				writePCMDelta(w, []byte("ab"))
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer s.Close()
			err := newTestClient(t, s.URL, nil).StreamPCMDocument(context.Background(), text, 16000, func([]byte) error { return nil })
			if status == 413 {
				if err != nil || requests.Load() < 3 {
					t.Fatalf("413 fallback requests=%d err=%v", requests.Load(), err)
				}
				return
			}
			var upstream *Error
			if !errors.As(err, &upstream) || upstream.Status != status || requests.Load() != 1 {
				t.Fatalf("status=%d requests=%d err=%v", status, requests.Load(), err)
			}
		})
	}
}

func TestStreamDocumentInterruptedAfterPCMDoesNotReplay(t *testing.T) {
	var requests atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		writePCMDelta(w, []byte("ok"))
	}))
	defer s.Close()
	var pcm strings.Builder
	err := newTestClient(t, s.URL, nil).StreamPCMDocument(context.Background(), strings.Repeat("测试", 100), 16000, func(b []byte) error { pcm.Write(b); return nil })
	if !errors.Is(err, io.ErrUnexpectedEOF) || pcm.String() != "ok" || requests.Load() != 1 {
		t.Fatalf("bytes %q requests=%d err=%v", pcm.String(), requests.Load(), err)
	}
}
