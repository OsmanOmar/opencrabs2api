package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"

	"opencrabs2api/internal/config"
	"opencrabs2api/internal/gemini"
)

// Keep metadata and numeric values opaque while changing model labels only.
func relabelResponseModel(body []byte, alias string) []byte {
	if alias == "" {
		return body
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(body, &doc) != nil || doc == nil {
		return body
	}
	var typ string
	_ = json.Unmarshal(doc["type"], &typ)
	var status string
	_ = json.Unmarshal(doc["status"], &status)
	if (doc["error"] != nil && !bytes.Equal(bytes.TrimSpace(doc["error"]), []byte("null"))) || typ == "error" || typ == "response.failed" || typ == "response.cancelled" || status == "failed" || status == "cancelled" {
		return body
	}
	changed := false
	var model string
	modelJSON := bytes.TrimSpace(doc["model"])
	if len(modelJSON) > 0 && modelJSON[0] == '"' && json.Unmarshal(modelJSON, &model) == nil {
		doc["model"], _ = json.Marshal(alias)
		changed = true
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return body
	}
	return out
}

// Native SSE writes one complete frame at a time. Replace its JSON data only;
// keep event/id/retry/comments, line endings, errors and argument deltas intact.
func relabelSSEModel(frame []byte, alias string) []byte {
	if alias == "" {
		return frame
	}
	lines := bytes.SplitAfter(frame, []byte("\n"))
	var data [][]byte
	var indexes []int
	var eventName string
	for i, line := range lines {
		line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		if bytes.HasPrefix(line, []byte("event:")) {
			eventName = strings.TrimSpace(string(line[6:]))
		}
		if bytes.HasPrefix(line, []byte("data:")) {
			data = append(data, bytes.TrimPrefix(line[5:], []byte(" ")))
			indexes = append(indexes, i)
		}
	}
	if len(data) == 0 {
		return frame
	}
	raw := bytes.Join(data, []byte("\n"))
	var event map[string]json.RawMessage
	if json.Unmarshal(raw, &event) != nil {
		return frame
	}
	var typ string
	_ = json.Unmarshal(event["type"], &typ)
	if typ == "" {
		typ = eventName
	}
	if typ == "error" || typ == "response.failed" || typ == "response.cancelled" || (event["error"] != nil && !bytes.Equal(bytes.TrimSpace(event["error"]), []byte("null"))) {
		return frame
	}
	if typ != "message_start" && !(strings.HasPrefix(typ, "response.") && event["response"] != nil) && event["choices"] == nil {
		return frame
	}
	labeled := raw
	switch {
	case typ == "message_start", strings.HasPrefix(typ, "response.") && event["response"] != nil:
		key := "response"
		if typ == "message_start" {
			key = "message"
		}
		value := relabelResponseModel(event[key], alias)
		if bytes.Equal(value, event[key]) {
			return frame
		}
		event[key] = value
		var err error
		labeled, err = json.Marshal(event)
		if err != nil {
			return frame
		}
	default:
		labeled = relabelResponseModel(raw, alias)
	}
	if bytes.Equal(raw, labeled) {
		return frame
	}
	first := indexes[0]
	ending := []byte("\n")
	if bytes.HasSuffix(lines[first], []byte("\r\n")) {
		ending = []byte("\r\n")
	}
	space := []byte{}
	if bytes.HasPrefix(lines[first], []byte("data: ")) {
		space = []byte(" ")
	}
	lines[first] = append(append(append([]byte("data:"), space...), labeled...), ending...)
	for _, i := range indexes[1:] {
		lines[i] = nil
	}
	return bytes.Join(lines, nil)
}

// Legacy converters can write fragments rather than complete SSE frames. Let
// their emitter use the alias directly; this wrapper is for native frames only.
type aliasStreamWriter struct {
	http.ResponseWriter
	alias string
}

func (w *aliasStreamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *aliasStreamWriter) Write(body []byte) (int, error) {
	labeled := relabelSSEModel(body, w.alias)
	n, err := w.ResponseWriter.Write(labeled)
	if err != nil {
		return 0, err
	}
	if n != len(labeled) {
		return 0, io.ErrShortWrite
	}
	return len(body), nil
}

func (g *Gateway) clientModels(raw []byte) []byte {
	aliases := g.cfg.Models.Aliases
	if len(aliases) == 0 && g.tts == nil {
		return raw
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return raw
	}
	var entries []map[string]json.RawMessage
	if json.Unmarshal(doc["data"], &entries) != nil {
		return raw
	}
	byID := map[string]map[string]json.RawMessage{}
	output := make([]map[string]json.RawMessage, 0, len(entries)+len(aliases))
	for _, entry := range entries {
		var id string
		_ = json.Unmarshal(entry["id"], &id)
		byID[id] = entry
		if _, shadowed := aliases[id]; !shadowed {
			output = append(output, entry)
		}
	}
	keys := make([]string, 0, len(aliases))
	for key := range aliases {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, alias := range keys {
		target := config.NormalizeModelID(aliases[alias])
		entry := byID[target]
		if entry == nil {
			continue
		}
		copy := make(map[string]json.RawMessage, len(entry)+2)
		for key, value := range entry {
			copy[key] = value
		}
		copy["id"], _ = json.Marshal(alias)
		copy["display_name"], _ = json.Marshal(target)
		copy["alias_for"], _ = json.Marshal(target)
		output = append(output, copy)
	}
	if g.tts != nil {
		ids := []string{g.cfg.TTS.Model}
		if g.googleSpeech != nil {
			ids = append(ids, gemini.Models()...)
		}
		for _, id := range ids {
			if byID[id] != nil {
				continue
			}
			if _, exists := aliases[id]; exists {
				continue
			}
			owner := "google"
			if id == g.cfg.TTS.Model {
				owner = "workbuddy"
			}
			modelID, _ := json.Marshal(id)
			ownedBy, _ := json.Marshal(owner)
			output = append(output, map[string]json.RawMessage{
				"id": modelID, "owned_by": ownedBy, "object": json.RawMessage(`"model"`),
				"created": json.RawMessage("0"), "output_modalities": json.RawMessage(`["audio"]`),
			})
		}
	}
	doc["data"], _ = json.Marshal(output)
	result, err := json.Marshal(doc)
	if err != nil {
		return raw
	}
	return result
}

func setAliasHeaders(w http.ResponseWriter, target, alias string) {
	if alias != "" {
		w.Header().Set("X-OpenCrabs2API-Model", target)
		w.Header().Set("X-OpenCrabs2API-Model-Alias", alias)
	}
}
