package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"opencrabs2api/internal/config"
)

func TestInstalledTokenReloadedWithoutNetwork(t *testing.T) {
	t.Setenv("OPENCRABS_API_KEY", "")
	c := config.Defaults()
	c.OpenCrabsHome = t.TempDir()
	c.DataDir = t.TempDir()
	path := filepath.Join(c.OpenCrabsHome, "keys.toml")
	write := func(value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("[providers.opencrabs]\napi_key = '"+value+"'\n[providers.other]\napi_key = 'never-used'\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	client := New(c)
	write("first-token")
	token, err := client.Token(context.Background())
	if err != nil || token != "first-token" {
		t.Fatalf("token=%q err=%v", token, err)
	}
	write("updated-token")
	token, err = client.Token(context.Background())
	if err != nil || token != "updated-token" {
		t.Fatalf("token=%q err=%v", token, err)
	}
	if client.Source() != "opencrabs_home" {
		t.Fatal(client.Source())
	}
}

func TestInstallPersistedAndReissuedWithSameIdentity(t *testing.T) {
	t.Setenv("OPENCRABS_API_KEY", "")
	calls := 0
	id := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/install" {
			t.Errorf("path %s", r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		next, _ := body["install_id"].(string)
		if !validID.MatchString(next) {
			t.Errorf("invalid ID %q", next)
		}
		if calls == 1 {
			id = next
			w.WriteHeader(409)
			return
		}
		if next != id || body["reissue"] != true {
			t.Error("reissue must preserve identity")
		}
		_, _ = w.Write([]byte(`{"token":"issued-token"}`))
	}))
	defer server.Close()
	c := config.Defaults()
	c.BaseURL = server.URL + "/v1"
	c.OpenCrabsHome = t.TempDir()
	c.DataDir = t.TempDir()
	_ = os.WriteFile(filepath.Join(c.OpenCrabsHome, "keys.toml"), []byte("[providers.opencrabs]\napi_key='must-not-leak-to-custom-host'"), 0600)
	client := New(c)
	token, err := client.Token(context.Background())
	if err != nil || token != "issued-token" {
		t.Fatalf("%q %v", token, err)
	}
	token, err = New(c).Token(context.Background())
	if err != nil || token != "issued-token" || calls != 2 {
		t.Fatalf("persisted token not reused: %q %v calls=%d", token, err, calls)
	}
}

func TestInstallRefusalKeepsIdentity(t *testing.T) {
	t.Setenv("OPENCRABS_API_KEY", "")
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(429) }))
	defer server.Close()
	c := config.Defaults()
	c.BaseURL = server.URL + "/v1"
	c.DataDir = t.TempDir()
	c.OpenCrabsHome = ""
	client := New(c)
	if _, err := client.Token(context.Background()); err == nil {
		t.Fatal("expected rate-limit error")
	}
	first, err := os.ReadFile(client.tokenPath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Token(context.Background()); err == nil {
		t.Fatal("expected rate-limit error")
	}
	second, _ := os.ReadFile(client.tokenPath())
	if string(first) != string(second) || calls != 2 {
		t.Fatal("identity changed or refusal retried")
	}
}

func TestUserAgentMatchesOpenCrabs062AndHonoursOverride(t *testing.T) {
	// Pinned to the 0.6.2 official client (identity::user_agent). Bump this
	// literal deliberately on each upstream release; a bare const comparison
	// would drift silently with the constant it is meant to check.
	if OpenCrabsUserAgent != "OpenCrabs/0.6.2" {
		t.Fatalf("OpenCrabsUserAgent = %q, want OpenCrabs/0.6.2", OpenCrabsUserAgent)
	}
	c := New(config.Defaults())
	if c.UserAgent() != OpenCrabsUserAgent {
		t.Fatalf("default UA = %q", c.UserAgent())
	}
	cfg := config.Defaults()
	cfg.UpstreamUserAgent = "  OpenCrabs/9.9.9  "
	if got := New(cfg).UserAgent(); got != "OpenCrabs/9.9.9" {
		t.Fatalf("override UA = %q", got)
	}
}

func TestInstallMintsFreshIdentityWhenReissueAlsoRefused(t *testing.T) {
	t.Setenv("OPENCRABS_API_KEY", "")
	var ids, uas []string
	var reissues []bool
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		uas = append(uas, r.Header.Get("User-Agent"))
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		next, _ := body["install_id"].(string)
		ids = append(ids, next)
		reissue, _ := body["reissue"].(bool)
		reissues = append(reissues, reissue)
		if calls <= 2 {
			w.WriteHeader(409)
			return
		}
		if reissue {
			t.Error("fresh identity must be requested without reissue")
		}
		_, _ = w.Write([]byte(`{"token":"fresh-token"}`))
	}))
	defer server.Close()
	c := config.Defaults()
	c.BaseURL = server.URL + "/v1"
	c.OpenCrabsHome = ""
	c.DataDir = t.TempDir()
	client := New(c)
	token, err := client.Token(context.Background())
	if err != nil || token != "fresh-token" || calls != 3 {
		t.Fatalf("token=%q err=%v calls=%d", token, err, calls)
	}
	if len(ids) != 3 || ids[0] == "" || ids[1] != ids[0] || ids[2] == ids[0] || !validID.MatchString(ids[2]) {
		t.Fatalf("identity ladder = %v", ids)
	}
	if !reissues[1] || reissues[0] || reissues[2] {
		t.Fatalf("reissue ladder = %v", reissues)
	}
	for _, ua := range uas {
		if ua != "OpenCrabs/0.6.2" {
			t.Fatalf("install UA = %q, want OpenCrabs/0.6.2", ua)
		}
	}
	token, err = New(c).Token(context.Background())
	if err != nil || token != "fresh-token" || calls != 3 {
		t.Fatalf("fresh identity not persisted: token=%q err=%v calls=%d", token, err, calls)
	}
}

func TestDirectTransportAndNoRedirects(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	c := New(config.Defaults())
	if c.HTTP.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("must ignore environment proxies")
	}
	if err := c.HTTP.CheckRedirect(nil, nil); err != http.ErrUseLastResponse {
		t.Fatal("must not follow credential-bearing redirects")
	}
}
