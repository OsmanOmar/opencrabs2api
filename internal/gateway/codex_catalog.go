package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"

	"opencrabs2api/internal/upstream"
)

// serveCodexCatalog answers Codex remote model-catalog discovery:
// GET /v1/models?client_version=<version> with the provider's credentials
// (OpenAI docs, "Roll out a gateway" / "Implement the catalog endpoint").
// Codex expects the complete ModelsResponse JSON ({"models": [...]}) with a
// unique, nonempty slug per entry; the OpenAI model-list shape served to
// other clients is insufficient for custom aliases. When
// models.codex_catalog_file is configured and valid, its bytes are returned
// verbatim so curated metadata (instruction templates, context window,
// reasoning tiers) is preserved for the requesting client version.
// Otherwise a minimal catalog satisfying the ModelInfo required fields is
// synthesized from the gateway's current model list.
func (g *Gateway) serveCodexCatalog(w http.ResponseWriter, r *http.Request) {
	if path := g.cfg.Models.CodexCatalogFile; path != "" {
		raw, err := readCodexCatalogFile(path)
		if err == nil {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Model-Catalog-Source", "codex_file")
			_, _ = w.Write(raw)
			return
		}
		slog.Warn("codex model catalog file unusable, serving synthesized catalog", "path", path, "error", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Model-Catalog-Source", "synthesized")
	_, _ = w.Write(g.synthesizeCodexCatalog())
}

// readCodexCatalogFile reads and validates a Codex ModelsResponse file. The
// checks mirror the client's deserializer rules that matter here: at least
// one model, unique nonempty slugs, and instructions present either as the
// legacy base_instructions string or as model_messages.instructions_template.
// The raw bytes are returned unchanged so fields from newer client schemas
// survive round-tripping.
func readCodexCatalogFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := upstream.ReadLimited(f, 4<<20)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse codex catalog: %w", err)
	}
	if len(doc.Models) == 0 {
		return nil, errors.New("codex catalog contains no models")
	}
	seen := map[string]bool{}
	for i, entry := range doc.Models {
		var slug string
		if err := json.Unmarshal(entry["slug"], &slug); err != nil || slug == "" {
			return nil, fmt.Errorf("codex catalog model %d has no valid slug", i)
		}
		if seen[slug] {
			return nil, fmt.Errorf("codex catalog slug %q is duplicated", slug)
		}
		seen[slug] = true
		if !hasCatalogInstructions(entry) {
			return nil, fmt.Errorf("codex catalog model %q has neither base_instructions nor model_messages.instructions_template", slug)
		}
	}
	return raw, nil
}

func hasCatalogInstructions(entry map[string]json.RawMessage) bool {
	if raw, ok := entry["base_instructions"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return true
		}
	}
	var messages map[string]json.RawMessage
	if raw, ok := entry["model_messages"]; ok && json.Unmarshal(raw, &messages) == nil {
		if v, ok := messages["instructions_template"]; ok {
			var s string
			if json.Unmarshal(v, &s) == nil {
				return true
			}
		}
	}
	return false
}

// synthesizeCodexCatalog builds a minimal ModelsResponse from the gateway's
// current client model list. Entries carry the fields ModelInfo requires on
// the wire (see codex-rs protocol openai_models.rs at the client's tag);
// audio-only speech models are omitted because Codex's picker is for chat
// models. Instruction fields are empty: this fallback exists so the endpoint
// stays schema-valid, and operators who need curated instructions should
// configure models.codex_catalog_file.
func (g *Gateway) synthesizeCodexCatalog() []byte {
	g.models.mu.RLock()
	raw := append([]byte{}, g.models.Data...)
	g.models.mu.RUnlock()
	var doc struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	models := []any{}
	if json.Unmarshal(g.clientModels(raw), &doc) == nil {
		seen := map[string]bool{}
		for _, entry := range doc.Data {
			var id string
			if err := json.Unmarshal(entry["id"], &id); err != nil || id == "" || seen[id] {
				continue
			}
			if isAudioOnlyEntry(entry) {
				continue
			}
			seen[id] = true
			display := id
			var disp string
			if err := json.Unmarshal(entry["display_name"], &disp); err == nil && disp != "" {
				display = disp
			}
			model := map[string]any{
				"slug":                         id,
				"display_name":                 display,
				"description":                  nil,
				"supported_reasoning_levels":   []any{},
				"shell_type":                   "unified_exec",
				"visibility":                   "list",
				"supported_in_api":             true,
				"priority":                     0,
				"availability_nux":             nil,
				"upgrade":                      nil,
				"support_verbosity":            false,
				"default_verbosity":            nil,
				"apply_patch_tool_type":        nil,
				"truncation_policy":            map[string]any{"mode": "tokens", "limit": 10000},
				"experimental_supported_tools": []any{},
				"base_instructions":            "",
				"model_messages":               map[string]any{"instructions_template": ""},
			}
			if cw, ok := entry["context_window"]; ok {
				var n float64
				if json.Unmarshal(cw, &n) == nil && n > 0 {
					model["context_window"] = json.RawMessage(cw)
				}
			}
			models = append(models, model)
		}
	}
	out, err := json.Marshal(map[string]any{"models": models})
	if err != nil {
		return []byte(`{"models":[]}`)
	}
	return out
}

func isAudioOnlyEntry(entry map[string]json.RawMessage) bool {
	var mods []string
	if err := json.Unmarshal(entry["output_modalities"], &mods); err != nil || len(mods) == 0 {
		return false
	}
	for _, m := range mods {
		if m == "text" {
			return false
		}
	}
	return true
}
