package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func codexCatalogRequest(g *Gateway, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Authorization", "Bearer "+localKey)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w
}

func coldCatalogGateway(t *testing.T) *Gateway {
	t.Helper()
	return setup(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"deepseek-v4.1-flash","object":"model"}]}`))
	})
}

func TestCodexCatalogServesConfiguredFileVerbatim(t *testing.T) {
	g := coldCatalogGateway(t)
	content := []byte(`{"models":[{"slug":"deepseek-v4.1-flash","display_name":"DeepSeek V4.1 Flash Free","base_instructions":"Help.","context_window":200000}]}`)
	path := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	g.cfg.Models.CodexCatalogFile = path
	w := codexCatalogRequest(g, "/v1/models?client_version=0.175.0")
	if w.Code != 200 || w.Body.String() != string(content) {
		t.Fatalf("codex catalog = %d %q, want verbatim file", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Model-Catalog-Source") != "codex_file" {
		t.Fatalf("source = %q", w.Header().Get("X-Model-Catalog-Source"))
	}
}

func TestCodexCatalogSynthesizedFallback(t *testing.T) {
	g := coldCatalogGateway(t)
	w := codexCatalogRequest(g, "/v1/models?client_version=0.175.0")
	if w.Code != 200 {
		t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
	var doc struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || len(doc.Models) == 0 {
		t.Fatalf("synthesized catalog invalid: %v %s", err, w.Body.String())
	}
	first := doc.Models[0]
	if first["slug"] != "deepseek-v4.1-flash" {
		t.Fatalf("first slug = %v, want deepseek-v4.1-flash", first["slug"])
	}
	for _, key := range []string{"display_name", "supported_reasoning_levels", "shell_type", "visibility", "supported_in_api", "priority", "truncation_policy", "experimental_supported_tools", "base_instructions", "model_messages"} {
		if _, ok := first[key]; !ok {
			t.Fatalf("synthesized entry missing required key %q: %v", key, first)
		}
	}
	for _, m := range doc.Models {
		if strings.Contains(m["slug"].(string), "hunyuan") {
			t.Fatalf("audio-only model leaked into codex catalog: %v", m["slug"])
		}
	}
}

func TestCodexCatalogInvalidFileFallsBackToSynthesized(t *testing.T) {
	g := coldCatalogGateway(t)
	path := filepath.Join(t.TempDir(), "catalog.json")
	dup := []byte(`{"models":[{"slug":"dup","base_instructions":"x"},{"slug":"dup","base_instructions":"y"}]}`)
	if err := os.WriteFile(path, dup, 0600); err != nil {
		t.Fatal(err)
	}
	g.cfg.Models.CodexCatalogFile = path
	w := codexCatalogRequest(g, "/v1/models?client_version=0.175.0")
	if w.Code != 200 || w.Body.String() == string(dup) {
		t.Fatalf("invalid file not rejected: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Model-Catalog-Source") != "synthesized" {
		t.Fatalf("source = %q, want synthesized fallback", w.Header().Get("X-Model-Catalog-Source"))
	}
}

func TestModelsListUnchangedWithoutClientVersion(t *testing.T) {
	g := coldCatalogGateway(t)
	w := codexCatalogRequest(g, "/v1/models")
	if w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}
	var doc struct {
		Object string `json:"object"`
		Data   []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || doc.Object != "list" || len(doc.Data) == 0 || doc.Data[0].ID != "deepseek-v4.1-flash" {
		t.Fatalf("plain /v1/models changed shape: %s", w.Body.String())
	}
}
