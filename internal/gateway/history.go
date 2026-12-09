package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"opencrabs2api/internal/jsonutil"
)

// Previous-response state is bounded, ephemeral and scoped to a local API key.
const historyLimit = 32 << 20

type historyEntry struct {
	Items []any
	Size  int
	At    time.Time
}
type history struct {
	mu      sync.Mutex
	entries map[string]historyEntry
	size    int
}

func inputItems(value any) []any {
	if s, ok := value.(string); ok {
		return []any{map[string]any{"role": "user", "content": s}}
	}
	return jsonutil.AsSlice(value)
}

func (h *history) expand(scope string, body map[string]any) error {
	previous, exists := body["previous_response_id"]
	if !exists || previous == nil {
		return nil
	}
	id, ok := previous.(string)
	if !ok || id == "" {
		return errors.New("previous_response_id must be a non-empty string")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	e, ok := h.entries[scope+":"+id]
	if !ok || time.Since(e.At) > time.Hour {
		return errors.New("previous_response_id is unknown, expired, or belongs to another API key; resend full input history")
	}
	items := append([]any{}, e.Items...)
	body["input"] = append(items, inputItems(body["input"])...)
	delete(body, "previous_response_id")
	return nil
}

func (h *history) save(scope string, request map[string]any, response []byte) {
	if v, ok := request["store"].(bool); ok && !v {
		return
	}
	var body map[string]any
	decoder := json.NewDecoder(bytes.NewReader(response))
	decoder.UseNumber()
	if decoder.Decode(&body) != nil {
		return
	}
	id := jsonutil.StringAt(body, "id")
	if id == "" {
		return
	}
	items := append([]any{}, inputItems(request["input"])...)
	items = append(items, jsonutil.AsSlice(body["output"])...)
	raw, _ := json.Marshal(items)
	if len(raw) > historyLimit/2 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.entries == nil {
		h.entries = map[string]historyEntry{}
	}
	key := scope + ":" + id
	if old, ok := h.entries[key]; ok {
		h.size -= old.Size
		delete(h.entries, key)
	}
	for k, e := range h.entries {
		if time.Since(e.At) > time.Hour {
			delete(h.entries, k)
			h.size -= e.Size
		}
	}
	for len(h.entries) >= 128 || h.size+len(raw) > historyLimit {
		oldest := ""
		var when time.Time
		for k, e := range h.entries {
			if oldest == "" || e.At.Before(when) {
				oldest = k
				when = e.At
			}
		}
		if oldest == "" {
			break
		}
		h.size -= h.entries[oldest].Size
		delete(h.entries, oldest)
	}
	h.entries[key] = historyEntry{Items: items, Size: len(raw), At: time.Now()}
	h.size += len(raw)
}

func completedResponse(stream []byte) []byte {
	// SSE permits CRLF, multiple data lines and no space after the colon.
	stream = bytes.ReplaceAll(stream, []byte("\r\n"), []byte("\n"))
	for _, frame := range bytes.Split(stream, []byte("\n\n")) {
		var data [][]byte
		for _, line := range bytes.Split(frame, []byte("\n")) {
			if bytes.HasPrefix(line, []byte("data:")) {
				data = append(data, bytes.TrimPrefix(line[5:], []byte(" ")))
			}
		}
		var event struct {
			Type     string          `json:"type"`
			Response json.RawMessage `json:"response"`
		}
		if json.Unmarshal(bytes.Join(data, []byte("\n")), &event) == nil && (event.Type == "response.completed" || event.Type == "response.incomplete") {
			return event.Response
		}
	}
	return nil
}
