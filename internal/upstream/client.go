package upstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/pelletier/go-toml/v2"
	"opencrabs2api/internal/config"
)

func init() {
	if r := fallbackResolver(); r != nil {
		net.DefaultResolver = r
	}
}

// OpenCrabsUserAgent is the official client User-Agent matching OpenCrabs 0.6.2.
// Upstream enforces client_required and blocks requests from third-party clients
// (e.g. Claude Desktop, claude-cli, opencrabs2api). Upstream builds this as
// "OpenCrabs/{VERSION}" (brain/provider/identity.rs), so it tracks the release.
const OpenCrabsUserAgent = "OpenCrabs/0.6.2"

// UserAgent is the identity sent to the inference endpoint: the configured
// upstream_user_agent override when set, otherwise OpenCrabsUserAgent.
func (c *Client) UserAgent() string {
	if ua := strings.TrimSpace(c.Config.UpstreamUserAgent); ua != "" {
		return ua
	}
	return OpenCrabsUserAgent
}

type Client struct {
	Config config.Config
	HTTP   *http.Client
	mu     sync.Mutex
	source string
}

func New(c config.Config) *Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil // Direct connection, including when HTTP(S)_PROXY is present.
	dialer := &net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}
	if r := fallbackResolver(); r != nil {
		dialer.Resolver = r
	}
	t.DialContext = dialer.DialContext
	t.ResponseHeaderTimeout = 120 * time.Second
	t.TLSHandshakeTimeout = 20 * time.Second
	t.MaxIdleConnsPerHost = 16
	return &Client{Config: c, HTTP: &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func fallbackResolver() *net.Resolver {
	if runtime.GOOS != "linux" {
		return nil
	}
	if _, err := os.Stat("/etc/resolv.conf"); err == nil {
		return nil
	}
	servers := discoverDNSServers()
	if len(servers) == 0 {
		servers = []string{"8.8.8.8:53", "1.1.1.1:53", "223.5.5.5:53"}
	}
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			var lastErr error
			for _, s := range servers {
				conn, err := d.DialContext(ctx, "udp", s)
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
	}
}

func discoverDNSServers() []string {
	var candidates []string
	for _, env := range []string{"DNS_SERVER", "TERMUX_DNS"} {
		if val := strings.TrimSpace(os.Getenv(env)); val != "" {
			for _, item := range strings.Split(val, ",") {
				if s := normalizeDNS(item); s != "" {
					candidates = append(candidates, s)
				}
			}
		}
	}
	termuxPrefix := os.Getenv("PREFIX")
	paths := []string{
		filepath.Join(termuxPrefix, "etc", "resolv.conf"),
		"/data/data/com.termux/files/usr/etc/resolv.conf",
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "nameserver") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if s := normalizeDNS(fields[1]); s != "" {
						candidates = append(candidates, s)
					}
				}
			}
		}
	}
	return candidates
}

func normalizeDNS(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	if !strings.Contains(host, ":") {
		return host + ":53"
	}
	return host
}

type install struct {
	BaseURL string `json:"base_url"`
	ID      string `json:"install_id"`
	Token   string `json:"token,omitempty"`
}

var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

func (c *Client) Source() string { c.mu.Lock(); defer c.mu.Unlock(); return c.source }

func (c *Client) tokenPath() string {
	sum := sha256.Sum256([]byte(c.Config.BaseURL))
	return filepath.Join(c.Config.DataDir, "install-"+hex.EncodeToString(sum[:8])+".json")
}

func (c *Client) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if token := strings.TrimSpace(os.Getenv("OPENCRABS_API_KEY")); token != "" {
		c.source = "environment"
		return token, nil
	}
	// Never disclose the user's installed token to a custom upstream URL.
	if c.Config.BaseURL == config.DefaultBaseURL && c.Config.OpenCrabsHome != "" {
		raw, err := os.ReadFile(filepath.Join(c.Config.OpenCrabsHome, "keys.toml"))
		if err == nil {
			var keys struct {
				Providers struct {
					OpenCrabs struct {
						APIKey string `toml:"api_key"`
					} `toml:"opencrabs"`
				} `toml:"providers"`
			}
			if err = toml.Unmarshal(raw, &keys); err != nil {
				return "", errors.New("cannot parse OpenCrabs keys.toml; fix it or set OPENCRABS_API_KEY")
			}
			if token := strings.TrimSpace(keys.Providers.OpenCrabs.APIKey); token != "" {
				c.source = "opencrabs_home"
				return token, nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("read OpenCrabs keys.toml: %w", err)
		}
	}
	state := install{BaseURL: c.Config.BaseURL}
	raw, err := os.ReadFile(c.tokenPath())
	if err == nil {
		if json.Unmarshal(raw, &state) != nil || state.BaseURL != c.Config.BaseURL || !validID.MatchString(state.ID) {
			return "", errors.New("invalid saved install state; repair the data directory")
		}
		if state.Token != "" {
			c.source = "install_token"
			return state.Token, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if !c.Config.AutoInstall {
		return "", errors.New("no OpenCrabs token found and auto_install is disabled")
	}
	if state.ID == "" {
		state.ID = config.Secret()[:32]
	}
	// Persist identity before the network call; a lost reply can be recovered
	// using this same ID. Never rotate identities on 401/403/429 or 5xx.
	if err = c.save(state); err != nil {
		return "", err
	}
	installCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	token, status, err := c.postInstall(installCtx, &state, false)
	if err != nil {
		return "", err
	}
	if status == http.StatusConflict {
		// The proxy already issued a token for this ID and we lost it: ask for
		// a reissue against the same identity, never a rotated one.
		token, status, err = c.postInstall(installCtx, &state, true)
		if err != nil {
			return "", err
		}
	}
	if status == http.StatusConflict {
		// The proxy will not reissue for this ID either (a proxy predating
		// reissue answers 409 again). The official client then mints one fresh
		// identity, persisted before it is asked about, so the install keeps
		// working instead of retrying a dead ID forever (opencrabs_acquire.rs).
		// Every other refusal below keeps the identity untouched.
		state.ID = config.Secret()[:32]
		state.Token = ""
		if err = c.save(state); err != nil {
			return "", err
		}
		token, status, err = c.postInstall(installCtx, &state, false)
		if err != nil {
			return "", err
		}
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("OpenCrabs install returned HTTP %d; keep this identity and retry later", status)
	}
	state.Token = token
	if err = c.save(state); err != nil {
		return "", err
	}
	c.source = "install_token"
	return state.Token, nil
}

// postInstall makes one install attempt for state.ID (optionally a reissue)
// and returns the issued token. A non-nil error is only a transport or reply
// failure; an HTTP refusal is reported through the status code so the caller
// can apply the acquire ladder (409 → reissue → fresh identity) itself.
func (c *Client) postInstall(ctx context.Context, state *install, reissue bool) (string, int, error) {
	body := map[string]any{"install_id": state.ID}
	if reissue {
		body["reissue"] = true
	}
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Config.BaseURL+"/install", strings.NewReader(string(data)))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.UserAgent())
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("OpenCrabs install request: %w", err)
	}
	raw, readErr := ReadLimited(resp.Body, 1<<20)
	status := resp.StatusCode
	resp.Body.Close()
	if readErr != nil {
		return "", status, readErr
	}
	if status != http.StatusOK {
		return "", status, nil
	}
	var reply struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(raw, &reply) != nil || strings.TrimSpace(reply.Token) == "" {
		return "", status, errors.New("OpenCrabs install response contains no token")
	}
	return reply.Token, status, nil
}

func (c *Client) save(s install) error {
	data, _ := json.MarshalIndent(s, "", "  ")
	return config.WritePrivate(c.tokenPath(), data)
}

func (c *Client) Do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	return c.DoWithHeaders(ctx, method, path, body, nil)
}

// DoWithHeaders sends a request to upstream, matching the exact header fingerprint
// of the official OpenCrabs 0.6.2 native client.
// Third-party headers (anthropic-*, x-stainless-*, x-claude-code-*, User-Agent, etc.)
// are completely discarded to eliminate fingerprint differences and avoid client_required blocks.
func (c *Client) DoWithHeaders(ctx context.Context, method, path string, body io.Reader, headers http.Header) (*http.Response, error) {
	token, err := c.Token(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Config.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", c.UserAgent())
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.HTTP.Do(req)
}

func ReadLimited(r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errors.New("upstream response exceeds size limit")
	}
	return b, nil
}
