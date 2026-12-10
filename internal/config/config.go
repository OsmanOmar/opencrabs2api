package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

const DefaultBaseURL = "https://inference.opencrabs.com/v1"

type Config struct {
	Listen         string   `json:"listen"`
	ServerKeys     []string `json:"server_keys"`
	BaseURL        string   `json:"base_url"`
	OpenCrabsHome  string   `json:"opencrabs_home"`
	DataDir        string   `json:"data_dir"`
	AutoInstall    bool     `json:"auto_install"`
	DefaultModel   string   `json:"default_model"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	MaxBodyMB      int      `json:"max_body_mb"`
	// ImageMaxDimension, ImageJPEGQuality and ImageBudgetTokens control how
	// inline base64 images are fitted to the upstream input ceiling: the
	// upstream pre-flight estimator counts image bytes as text, so screenshots
	// have to be re-encoded (and, when that is not enough, dropped) before a
	// long computer-use thread can be sent at all. The default budget is the
	// upstream ceiling itself, so a request the upstream would accept is never
	// altered and no headroom is given up up front. A budget of 0 disables it.
	ImageMaxDimension int           `json:"image_max_dimension,omitempty"`
	ImageJPEGQuality  int           `json:"image_jpeg_quality,omitempty"`
	ImageBudgetTokens int           `json:"image_budget_tokens,omitempty"`
	ProtocolMode      string        `json:"protocol_mode"`
	UpstreamUserAgent string        `json:"upstream_user_agent"`
	Logging           LoggingConfig `json:"logging"`
	Models            ModelsConfig  `json:"models,omitempty"`
	TTS               TTSConfig     `json:"tts"`
}

// LoggingConfig controls the optional rotating log file sink (adopted from
// opencode2api v1.5.2, #116). FilePath empty keeps the default stderr logging;
// when set, slog output goes only to that file (rotated at 32 MiB, one backup).
type LoggingConfig struct {
	FilePath string `json:"file_path,omitempty"`
}

// TTSConfig contains the WorkBuddy and optional Gemini speech settings.
type TTSConfig struct {
	ReadAloudModel string  `json:"read_aloud_model,omitempty"`
	GeminiKeyFile  string  `json:"gemini_key_file,omitempty"`
	GeminiVoice    string  `json:"gemini_voice,omitempty"`
	GeminiProxy    *string `json:"gemini_proxy,omitempty"`
	Enabled        bool    `json:"enabled"`
	Endpoint       string  `json:"endpoint"`
	AuthFile       string  `json:"auth_file"`
	Proxy          string  `json:"proxy"`
	Model          string  `json:"model"`
	Voice          string  `json:"voice"`
	SampleRate     int     `json:"sample_rate"`
	Sanitize       bool    `json:"sanitize"`
	MaxInputRunes  int     `json:"max_input_runes"`
	ChunkRunes     int     `json:"chunk_runes"`
	MaxConcurrent  int     `json:"max_concurrent"`
	TimeoutSeconds int     `json:"timeout_seconds"`
}

func defaultTTSAuthFile() string {
	if dir := os.Getenv("LOCALAPPDATA"); dir != "" {
		return filepath.Join(dir, "CodeBuddyExtension", "Data", "Public", "auth", "Tencent-Cloud.coding-copilot.info")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codebuddy", "auth", "Tencent-Cloud.coding-copilot.info")
}

func Defaults() Config {
	home, _ := os.UserHomeDir()
	return Config{
		Listen: "127.0.0.1:8088", BaseURL: DefaultBaseURL, OpenCrabsHome: filepath.Join(home, ".opencrabs"),
		DataDir: "data", AutoInstall: true, DefaultModel: "deepseek-v4.1-flash", TimeoutSeconds: 300,
		MaxBodyMB: 32, ProtocolMode: "native",
		ImageMaxDimension: 1024, ImageJPEGQuality: 75, ImageBudgetTokens: 400000,
		TTS: TTSConfig{
			GeminiVoice: "Kore",
			Enabled:     true, Endpoint: "https://www.workbuddy.ai/v2/audio/speech", AuthFile: defaultTTSAuthFile(),
			Model: "hunyuan-tts-2.5", Voice: "f191_female_cn_tts2.5_flash", SampleRate: 24000,
			Sanitize: true, MaxInputRunes: 20000, ChunkRunes: 280, MaxConcurrent: 2, TimeoutSeconds: 60,
		},
	}
}

func Secret() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Load creates a usable private local config on first launch. Environment
// overrides are intentionally never persisted to the file.
func Load(path string) (Config, error) {
	c := Defaults()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		c.ServerKeys = []string{"sk-oc2-" + Secret()}
		raw, _ = json.MarshalIndent(c, "", "  ")
		if err = WritePrivate(path, append(raw, '\n')); err != nil {
			return c, err
		}
	} else if err != nil {
		return c, err
	} else {
		d := json.NewDecoder(strings.NewReader(string(raw)))
		d.DisallowUnknownFields()
		if err = d.Decode(&c); err != nil {
			return c, fmt.Errorf("config: %w", err)
		}
		if err = d.Decode(new(any)); err != io.EOF {
			return c, errors.New("config must contain one JSON object")
		}
	}
	if s := os.Getenv("OPENCRABS2API_LISTEN"); s != "" {
		c.Listen = s
	}
	if s := os.Getenv("OPENCRABS2API_KEY"); s != "" {
		c.ServerKeys = []string{s}
	}
	if s := os.Getenv("OPENCRABS_HOME"); s != "" {
		c.OpenCrabsHome = s
	}
	if s := os.Getenv("OPENCRABS2API_BASE_URL"); s != "" {
		c.BaseURL = s
	}
	if s := os.Getenv("OPENCRABS2API_DATA_DIR"); s != "" {
		c.DataDir = s
	}
	if s := os.Getenv("OPENCRABS2API_MODEL"); s != "" {
		c.DefaultModel = s
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return c, fmt.Errorf("listen: %w", err)
	}
	if len(c.ServerKeys) == 0 {
		return c, errors.New("server_keys must contain at least one local API key")
	}
	for _, k := range c.ServerKeys {
		if len(strings.TrimSpace(k)) < 16 || strings.ContainsAny(k, "\r\n") {
			return c, errors.New("each server key must be at least 16 characters, without line breaks")
		}
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return c, errors.New("base_url must be an HTTP(S) API base URL without credentials, query or fragment")
	}
	if c.TimeoutSeconds < 1 || c.TimeoutSeconds > 3600 {
		return c, errors.New("timeout_seconds must be 1..3600")
	}
	if c.MaxBodyMB < 1 || c.MaxBodyMB > 128 {
		return c, errors.New("max_body_mb must be 1..128")
	}
	if c.ImageMaxDimension < 0 || c.ImageMaxDimension > 4096 {
		return c, errors.New("image_max_dimension must be 0..4096")
	}
	if c.ImageMaxDimension > 0 && (c.ImageJPEGQuality < 1 || c.ImageJPEGQuality > 100) {
		return c, errors.New("image_jpeg_quality must be 1..100")
	}
	if c.ImageBudgetTokens < 0 || c.ImageBudgetTokens > 1000000 {
		return c, errors.New("image_budget_tokens must be 0..1000000")
	}
	if c.ProtocolMode != "native" && c.ProtocolMode != "chat" {
		return c, errors.New("protocol_mode must be native or chat")
	}
	if strings.TrimSpace(c.DefaultModel) == "" {
		return c, errors.New("default_model is required")
	}
	c.UpstreamUserAgent = strings.TrimSpace(c.UpstreamUserAgent)
	if len(c.UpstreamUserAgent) > 256 || strings.IndexFunc(c.UpstreamUserAgent, unicode.IsControl) >= 0 {
		return c, errors.New("upstream_user_agent must be at most 256 characters without control characters")
	}
	if err := ValidateModelAliases(c.Models.Aliases); err != nil {
		return c, err
	}
	if c.TTS.Enabled {
		if err := validateTTS(&c.TTS); err != nil {
			return c, err
		}
	}
	if c.DataDir == "" {
		return c, errors.New("data_dir is required")
	}
	if !filepath.IsAbs(c.DataDir) {
		c.DataDir = filepath.Join(filepath.Dir(path), c.DataDir)
	}
	if c.Logging.FilePath != "" {
		resolved, err := resolveLogFilePath(path, c)
		if err != nil {
			return c, err
		}
		c.Logging.FilePath = resolved
	}
	if c.Models.CodexCatalogFile != "" && !filepath.IsAbs(c.Models.CodexCatalogFile) {
		c.Models.CodexCatalogFile = filepath.Join(filepath.Dir(path), c.Models.CodexCatalogFile)
	}
	if abs, err := filepath.Abs(c.Models.CodexCatalogFile); c.Models.CodexCatalogFile != "" && err == nil {
		c.Models.CodexCatalogFile = abs
	}
	return c, nil
}

// resolveLogFilePath makes the log file path absolute (relative to the config
// directory, like DataDir) and rejects paths that would clobber the config or
// the gateway's own state files.
func resolveLogFilePath(configPath string, c Config) (string, error) {
	p := c.Logging.FilePath
	if !filepath.IsAbs(p) {
		p = filepath.Join(filepath.Dir(configPath), p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("logging.file_path: %w", err)
	}
	configAbs, _ := filepath.Abs(configPath)
	protected := []string{configAbs, filepath.Join(c.DataDir, "models.json")}
	for _, candidate := range protected {
		if strings.EqualFold(abs, candidate) {
			return "", errors.New("logging.file_path must not overwrite the config or state files")
		}
	}
	base := strings.ToLower(filepath.Base(abs))
	if strings.EqualFold(filepath.Dir(abs), c.DataDir) && strings.HasPrefix(base, "install-") && strings.HasSuffix(base, ".json") {
		return "", errors.New("logging.file_path must not overwrite the config or state files")
	}
	if info, err := os.Stat(abs); err == nil && info.IsDir() {
		return "", errors.New("logging.file_path must be a file path, not a directory")
	}
	return abs, nil
}

// Older configurations use the same explicit route for both providers.
func (c TTSConfig) GeminiProxyURL() string {
	if c.GeminiProxy != nil {
		return strings.TrimSpace(*c.GeminiProxy)
	}
	return c.Proxy
}

func validateTTS(c *TTSConfig) error {
	c.ReadAloudModel = strings.TrimSpace(c.ReadAloudModel)
	c.GeminiKeyFile = strings.TrimSpace(c.GeminiKeyFile)
	c.GeminiVoice = strings.TrimSpace(c.GeminiVoice)
	c.Endpoint = strings.TrimSpace(c.Endpoint)
	c.AuthFile = strings.TrimSpace(c.AuthFile)
	c.Proxy = strings.TrimSpace(c.Proxy)
	c.Model = strings.TrimSpace(c.Model)
	c.Voice = strings.TrimSpace(c.Voice)
	if u, err := url.Parse(c.Endpoint); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" {
		return errors.New("tts.endpoint must be an HTTP(S) URL without credentials or fragment")
	}
	if c.AuthFile == "" {
		return errors.New("tts.auth_file is required")
	}
	for _, route := range []struct{ field, value string }{{"proxy", c.Proxy}, {"gemini_proxy", c.GeminiProxyURL()}} {
		if route.value == "" {
			continue
		}
		if u, err := url.Parse(route.value); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
			return fmt.Errorf("tts.%s must be an HTTP(S) proxy URL without credentials", route.field)
		}
	}
	if c.Model == "" || c.Voice == "" {
		return errors.New("tts.model and tts.voice are required")
	}
	if c.SampleRate < 8000 || c.SampleRate > 48000 {
		return errors.New("tts.sample_rate must be 8000..48000")
	}
	if c.MaxInputRunes < 100 || c.MaxInputRunes > 200000 {
		return errors.New("tts.max_input_runes must be 100..200000")
	}
	if c.ChunkRunes < 20 || c.ChunkRunes > 500 || c.ChunkRunes > c.MaxInputRunes {
		return errors.New("tts.chunk_runes must be 20..500 and at most max_input_runes")
	}
	if c.MaxConcurrent < 1 || c.MaxConcurrent > 8 {
		return errors.New("tts.max_concurrent must be 1..8")
	}
	if c.TimeoutSeconds < 5 || c.TimeoutSeconds > 300 {
		return errors.New("tts.timeout_seconds must be 5..300")
	}
	return nil
}

func WritePrivate(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(name, path)
}
