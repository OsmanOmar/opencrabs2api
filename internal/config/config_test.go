package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestFirstRunCreatesPersistentKeyAndEnvironmentStaysPrivate(t *testing.T) {
	t.Setenv("OPENCRABS2API_KEY", "")
	path := filepath.Join(t.TempDir(), "config.json")
	a, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if a.ServerKeys[0] != b.ServerKeys[0] || len(a.ServerKeys[0]) < 32 {
		t.Fatal("key not stable")
	}
	t.Setenv("OPENCRABS2API_KEY", "environment-secret-123456789")
	c, err := Load(path)
	if err != nil || c.ServerKeys[0] != "environment-secret-123456789" {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var disk Config
	_ = json.Unmarshal(raw, &disk)
	if disk.ServerKeys[0] != a.ServerKeys[0] {
		t.Fatal("environment secret persisted")
	}
}

func TestUpstreamUserAgentValidation(t *testing.T) {
	write := func(ua string) string {
		path := filepath.Join(t.TempDir(), "config.json")
		raw, _ := json.Marshal(map[string]any{"server_keys": []string{"local-alias-test-key"}, "upstream_user_agent": ua})
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	c, err := Load(write("  OpenCrabs/0.6.2  "))
	if err != nil || c.UpstreamUserAgent != "OpenCrabs/0.6.2" {
		t.Fatalf("valid UA rejected or not trimmed: %q %v", c.UpstreamUserAgent, err)
	}
	if _, err := Load(write("bad\r\nagent")); err == nil {
		t.Fatal("UA with line breaks accepted")
	}
	if _, err := Load(write(string(make([]byte, 257)))); err == nil {
		t.Fatal("overlong UA accepted")
	}
}

func TestLoggingFilePathResolutionAndProtection(t *testing.T) {
	dir := t.TempDir()
	write := func(cfg map[string]any) string {
		path := filepath.Join(dir, "config.json")
		raw, _ := json.Marshal(cfg)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	base := map[string]any{"server_keys": []string{"local-alias-test-key"}, "data_dir": "state"}
	ok := map[string]any{}
	for k, v := range base {
		ok[k] = v
	}
	ok["logging"] = map[string]any{"file_path": "state/gateway.log"}
	c, err := Load(write(ok))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "state", "gateway.log"); c.Logging.FilePath != want {
		t.Fatalf("resolved = %q, want %q", c.Logging.FilePath, want)
	}
	for _, bad := range []string{"config.json", "state/models.json", "state/install-0123abcd.json"} {
		cfg := map[string]any{}
		for k, v := range base {
			cfg[k] = v
		}
		cfg["logging"] = map[string]any{"file_path": bad}
		if _, err := Load(write(cfg)); err == nil {
			t.Fatalf("protected log path %q accepted", bad)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0700); err != nil {
		t.Fatal(err)
	}
	dirCfg := map[string]any{}
	for k, v := range base {
		dirCfg[k] = v
	}
	dirCfg["logging"] = map[string]any{"file_path": "state"}
	if _, err := Load(write(dirCfg)); err == nil {
		t.Fatal("directory as log file accepted")
	}
}

func TestCodexCatalogFileResolution(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw, _ := json.Marshal(map[string]any{
		"server_keys": []string{"local-alias-test-key"},
		"models":      map[string]any{"codex_catalog_file": "catalog.json"},
	})
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "catalog.json"); c.Models.CodexCatalogFile != want {
		t.Fatalf("resolved = %q, want %q", c.Models.CodexCatalogFile, want)
	}
}

func TestSpeechProviderProxyRoutes(t *testing.T) {
	cfg := Defaults().TTS
	cfg.Proxy = "http://127.0.0.1:8011"
	if cfg.GeminiProxyURL() != cfg.Proxy {
		t.Fatal("existing configurations must use their proxy for both providers")
	}
	direct := ""
	cfg.GeminiProxy = &direct
	if cfg.GeminiProxyURL() != "" {
		t.Fatal("an explicit empty Gemini proxy must select a direct connection")
	}
	separate := "http://127.0.0.1:8012"
	cfg.Proxy, cfg.GeminiProxy = "", &separate
	if err := validateTTS(&cfg); err != nil || cfg.GeminiProxyURL() != separate || cfg.Proxy != "" {
		t.Fatalf("separate provider routes: %v", err)
	}
	invalid := "missing-scheme"
	cfg.GeminiProxy = &invalid
	if err := validateTTS(&cfg); err == nil {
		t.Fatal("invalid Gemini proxy accepted")
	}
}
