package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"opencrabs2api/internal/config"
	"opencrabs2api/internal/gemini"
	"opencrabs2api/internal/httpx"
	"opencrabs2api/internal/identity"
	"opencrabs2api/internal/jsonutil"
	"opencrabs2api/internal/protocol"
	"opencrabs2api/internal/upstream"
	"opencrabs2api/internal/workbuddy"
	"opencrabs2api/webui"
)

type Gateway struct {
	cfg          config.Config
	up           *upstream.Client
	tts          *workbuddy.Client
	googleSpeech interface {
		PCM(context.Context, string, string, string, string) ([]byte, error)
		PCMWithUsage(context.Context, string, string, string, string) ([]byte, *protocol.Usage, error)
	}
	models       catalog
	history      history
	media        mediaLimits
	started      time.Time
	requests     atomic.Int64
	failures     atomic.Int64
	active       atomic.Int64
	inputTokens  atomic.Int64
	outputTokens atomic.Int64
	logMu        sync.Mutex
	recent       []requestLog
}
type requestLog struct {
	ID         string    `json:"id"`
	Time       time.Time `json:"time"`
	Path       string    `json:"path"`
	Model      string    `json:"model"`
	Status     int       `json:"status"`
	DurationMS int64     `json:"duration_ms"`
	Stream     bool      `json:"stream"`
}

func New(c config.Config, up *upstream.Client) *Gateway {
	g := &Gateway{cfg: c, up: up, started: time.Now()}
	if c.TTS.Enabled {
		g.tts = workbuddy.New(c.TTS)
		if c.TTS.GeminiKeyFile != "" {
			g.googleSpeech = gemini.New(c.TTS.GeminiProxyURL(), c.TTS.GeminiKeyFile, c.TTS.MaxConcurrent)
		}
	}
	g.initModels()
	return g
}

// finishRequest records one completed request in the counters and the bounded
// recent-request log. Handlers defer it with pointers so the status and model a
// fail() call settled on are what gets recorded.
func (g *Gateway) finishRequest(r *http.Request, id string, started time.Time, status *int, model *string, stream *bool) {
	g.active.Add(-1)
	if *status >= 400 {
		g.failures.Add(1)
	}
	entry := requestLog{id, started, r.URL.Path, *model, *status, time.Since(started).Milliseconds(), *stream}
	g.logMu.Lock()
	g.recent = append([]requestLog{entry}, g.recent...)
	if len(g.recent) > 100 {
		g.recent = g.recent[:100]
	}
	g.logMu.Unlock()
	slog.Info("request", "id", id, "path", r.URL.Path, "model", *model, "status", *status, "duration_ms", entry.DurationMS)
}

func (g *Gateway) authenticate(r *http.Request) (string, bool) {
	token := r.Header.Get("X-Api-Key")
	if h := r.Header.Get("Authorization"); h != "" {
		parts := strings.Fields(h)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			return "", false
		}
		token = parts[1]
	}
	got := sha256.Sum256([]byte(token))
	valid := 0
	for _, key := range g.cfg.ServerKeys {
		want := sha256.Sum256([]byte(key))
		valid |= subtle.ConstantTimeCompare(got[:], want[:])
	}
	return hex.EncodeToString(got[:]), valid == 1 && token != ""
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := identity.RandomID("req", 12)
	w.Header().Set("X-Request-Id", id)
	w.Header().Set("X-OpenCrabs2API-Request-Id", id)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	p := protocol.Chat
	if strings.HasPrefix(r.URL.Path, "/v1/messages") {
		p = protocol.Anthropic
	}
	fail := func(status int, message string) {
		protocol.WriteError(w, p, status, message, "invalid_request_error", id)
	}
	if r.URL.Path == "/healthz" && r.Method == "GET" {
		httpx.WriteJSON(w, 200, map[string]any{"status": "ok", "service": "opencrabs2api"})
		return
	}
	if r.URL.Path == "/api/hello" && r.Method == "HEAD" {
		w.WriteHeader(http.StatusOK)
		return
	}
	// Registered before authenticate: the Claude Desktop read-aloud client
	// opens this socket without any headers and cannot carry the local key.
	if r.URL.Path == readAloudPath {
		if r.Method != "GET" {
			fail(405, "use GET")
			return
		}
		g.readAloud(w, r, id)
		return
	}
	if r.URL.Path == "/" || r.URL.Path == "/app.js" || r.URL.Path == "/style.css" {
		if r.Method != "GET" && r.Method != "HEAD" {
			fail(405, "method not allowed")
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'")
		http.FileServer(http.FS(webui.Files)).ServeHTTP(w, r)
		return
	}
	scope, ok := g.authenticate(r)
	if !ok {
		protocol.WriteError(w, p, 401, "invalid or missing local API key", "authentication_error", id)
		return
	}
	switch r.URL.Path {
	case "/v1/models":
		if r.Method != "GET" {
			fail(405, "use GET")
			return
		}
		if r.URL.Query().Has("client_version") {
			g.serveCodexCatalog(w, r)
			return
		}
		g.models.mu.RLock()
		data := append([]byte{}, g.models.Data...)
		source := g.models.Source
		g.models.mu.RUnlock()
		data = g.clientModels(data)
		w.Header().Set("X-Model-Catalog-Source", source)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	case "/admin/status":
		if r.Method != "GET" {
			fail(405, "use GET")
			return
		}
		g.status(w)
	case "/admin/models/refresh":
		if r.Method != "POST" {
			fail(405, "use POST")
			return
		}
		if err := g.RefreshModels(r.Context()); err != nil {
			protocol.WriteError(w, p, 502, err.Error(), "upstream_error", id)
			return
		}
		g.status(w)
	case "/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/messages/count_tokens", "/v1/images/generations":
		if r.Method != "POST" {
			fail(405, "use POST")
			return
		}
		if r.URL.Path == "/v1/responses" {
			p = protocol.Responses
		}
		g.inference(w, r, p, id, scope)
	case "/v1/audio/speech":
		if r.Method != "POST" {
			fail(405, "use POST")
			return
		}
		g.audioSpeech(w, r, id)
	default:
		fail(404, "endpoint not found")
	}
}

func (g *Gateway) status(w http.ResponseWriter) {
	g.models.mu.RLock()
	var models any
	_ = json.Unmarshal(g.clientModels(g.models.Data), &models)
	cat := map[string]any{"source": g.models.Source, "updated_at": g.models.Updated, "last_error": g.models.LastError}
	g.models.mu.RUnlock()
	g.logMu.Lock()
	recent := append([]requestLog{}, g.recent...)
	g.logMu.Unlock()
	httpx.WriteJSON(w, 200, map[string]any{"service": "opencrabs2api", "protocol_mode": g.cfg.ProtocolMode, "uptime_seconds": int(time.Since(g.started).Seconds()), "base_url": g.cfg.BaseURL, "upstream_user_agent": g.up.UserAgent(), "connection": "direct", "credential_source": g.up.Source(), "default_model": g.cfg.DefaultModel, "models": models, "model_aliases": g.cfg.Models.Aliases, "catalog": cat, "tts": g.ttsStatus(), "requests": g.requests.Load(), "failures": g.failures.Load(), "active": g.active.Load(), "input_tokens": g.inputTokens.Load(), "output_tokens": g.outputTokens.Load(), "recent_requests": recent})
}

func (g *Gateway) inference(w http.ResponseWriter, r *http.Request, p protocol.Protocol, id, scope string) {
	started := time.Now()
	status := 200
	model := ""
	stream := false
	g.requests.Add(1)
	g.active.Add(1)
	defer g.finishRequest(r, id, started, &status, &model, &stream)
	fail := func(code int, message, kind string) {
		status = code
		protocol.WriteError(w, p, code, message, kind, id)
	}
	rawInput, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(g.cfg.MaxBodyMB)<<20))
	if readErr != nil {
		code := 400
		var big *http.MaxBytesError
		if errors.As(readErr, &big) {
			code = 413
		}
		fail(code, "cannot read request body", "invalid_request_error")
		return
	}
	dec := json.NewDecoder(bytes.NewReader(rawInput))
	dec.UseNumber()
	var input map[string]any
	if err := dec.Decode(&input); err != nil {
		code := 400
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			code = 413
		}
		fail(code, "invalid JSON request: "+err.Error(), "invalid_request_error")
		return
	}
	if input == nil {
		fail(400, "request must be a JSON object", "invalid_request_error")
		return
	}
	if err := jsonutil.EnsureEOF(dec); err != nil {
		code := 400
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			code = 413
		}
		fail(code, "request must contain one JSON object", "invalid_request_error")
		return
	}
	if value, exists := input["stream"]; exists {
		var valid bool
		stream, valid = value.(bool)
		if !valid {
			fail(400, "stream must be a boolean", "invalid_request_error")
			return
		}
	}
	model = jsonutil.StringAt(input, "model")
	originalModel := model
	if _, present := input["model"]; present && model == "" {
		fail(400, "model must be a non-empty string", "invalid_request_error")
		return
	}
	imageRequest := r.URL.Path == "/v1/images/generations"
	if imageRequest && model == "" {
		model = "gemini-2.5-flash-image"
	}
	model, alias := g.cfg.ResolveModel(model)
	if model == "" {
		fail(400, "model must resolve to a non-empty ID", "invalid_request_error")
		return
	}
	input["model"] = model
	setAliasHeaders(w, model, alias)
	if g.cfg.ProtocolMode == "native" {
		status = g.nativeInference(w, r, p, id, scope, rawInput, input, originalModel != model, stream, alias)
		return
	}
	if r.URL.Path == "/v1/messages/count_tokens" {
		fail(404, "token counting is unavailable in Chat-only mode", "not_found_error")
		return
	}
	if imageRequest && stream {
		fail(400, "image streaming is not supported", "invalid_request_error")
		return
	}
	if p == protocol.Responses {
		if input["background"] == true || input["conversation"] != nil {
			fail(400, "background and server-managed conversation are not supported", "invalid_request_error")
			return
		}
		if v, ok := input["input"]; !ok || (inputItems(v) == nil) {
			fail(400, "input must be a string or an array", "invalid_request_error")
			return
		}
		if err := g.history.expand(scope, input); err != nil {
			fail(400, err.Error(), "invalid_request_error")
			return
		}
	} else if !imageRequest {
		msgs, ok := input["messages"].([]any)
		if !ok || len(msgs) == 0 {
			fail(400, "messages must be a non-empty array", "invalid_request_error")
			return
		}
		for _, v := range msgs {
			m, ok := v.(map[string]any)
			if !ok || jsonutil.StringAt(m, "role") == "" {
				fail(400, "each message must be an object with a role", "invalid_request_error")
				return
			}
		}
	}
	outgoing := input
	var err error
	if !imageRequest {
		outgoing, err = protocol.PrepareRequest(p, protocol.Chat, input, g.cfg.BaseURL)
		if err != nil {
			fail(400, err.Error(), "invalid_request_error")
			return
		}
		normalizeThinking(outgoing)
	}
	outgoing["stream"] = stream
	if stream {
		options := jsonutil.MapAt(outgoing, "stream_options")
		if options == nil {
			options = map[string]any{}
		}
		options["include_usage"] = true
		outgoing["stream_options"] = options
	}
	if !stream {
		delete(outgoing, "stream_options")
	}
	if imageRequest {
		delete(outgoing, "stream")
	}
	data, err := json.Marshal(outgoing)
	if err != nil {
		fail(400, "invalid request body", "invalid_request_error")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(g.cfg.TimeoutSeconds)*time.Second)
	defer cancel()
	path := "/chat/completions"
	if imageRequest {
		path = "/images/generations"
	}
	resp, _, err := g.doWithMediaRecovery(ctx, http.MethodPost, path, r.Header, data, outgoing,
		mediaSessionKey(r, input, scope), g.mediaRouteKey(jsonutil.StringAt(outgoing, "model")))
	if err != nil {
		if r.Context().Err() != nil {
			status = 499
			return
		}
		code := 502
		var timeout net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
			code = 504
		}
		fail(code, "OpenCrabs request failed: "+err.Error(), "upstream_error")
		return
	}
	defer resp.Body.Close()
	if v := resp.Header.Get("Retry-After"); validRetryAfter(v) {
		w.Header().Set("Retry-After", v)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := fmt.Sprintf("OpenCrabs upstream returned HTTP %d", resp.StatusCode)
		if detail := g.upstreamDetail(resp); detail != "" {
			message += ": " + detail
		}
		if resp.StatusCode == 401 {
			message += "; the installation token is rejected. Open OpenCrabs to check its credentials, or set OPENCRABS_API_KEY"
		}
		if resp.StatusCode == 429 {
			message += "; retry after the upstream rate limit resets"
		}
		code := resp.StatusCode
		if code < 400 {
			code = 502
		}
		fail(code, message, "upstream_error")
		return
	}
	isSSE := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	if stream {
		if !isSSE {
			fail(502, "upstream returned a non-SSE response for a streaming request", "upstream_error")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		sw := &streamWriter{ResponseWriter: w, capture: p == protocol.Responses && input["store"] != false}
		var usage protocol.Usage
		clientModel := model
		if alias != "" {
			clientModel = alias
		}
		if p == protocol.Chat {
			if alias != "" {
				sw.externalDeadline = true
				sw.ResponseWriter = &aliasStreamWriter{ResponseWriter: w, alias: alias}
				usage, err = relayNativeStream(ctx, sw, resp.Body, p, 10*time.Second)
			} else {
				usage, _, err = protocol.ForwardStream(ctx, sw, resp.Body, protocol.Chat, clientModel)
			}
		} else {
			usage, _, err = protocol.TranscodeStream(ctx, sw, resp.Body, protocol.Chat, p, clientModel)
		}
		g.inputTokens.Add(int64(usage.Input))
		g.outputTokens.Add(int64(usage.Output))
		if err != nil {
			status = 502
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				status = 504
			}
			if r.Context().Err() != nil {
				status = 499
			}
			return
		}
		if sw.capture {
			g.history.save(scope, input, completedResponse(sw.buf.Bytes()))
		}
		return
	}
	var raw []byte
	if isSSE {
		counter := &countingReader{r: io.LimitReader(resp.Body, (64<<20)+1)}
		raw, err = protocol.CollapseStream(counter, protocol.Chat, model)
		if err == nil && counter.n > 64<<20 {
			fail(502, "upstream response exceeds 64 MiB", "upstream_error")
			return
		}
	} else {
		raw, err = upstream.ReadLimited(resp.Body, 64<<20)
	}
	if err != nil {
		fail(502, "cannot read upstream response: "+err.Error(), "upstream_error")
		return
	}
	if !json.Valid(raw) {
		fail(502, "upstream returned invalid JSON", "upstream_error")
		return
	}
	if !imageRequest {
		usage, _ := protocol.ResponseUsage(protocol.Chat, raw)
		g.inputTokens.Add(int64(usage.Input))
		g.outputTokens.Add(int64(usage.Output))
		// Validate even Chat pass-through, so HTTP 200 error envelopes never look successful.
		converted, convertErr := protocol.ConvertResponse(protocol.Chat, protocol.Responses, raw)
		if convertErr != nil {
			fail(502, "invalid upstream response: "+convertErr.Error(), "upstream_error")
			return
		}
		if p == protocol.Responses {
			raw = converted
		} else if p != protocol.Chat {
			raw, err = protocol.ConvertResponse(protocol.Chat, p, raw)
		}
		if err != nil {
			fail(502, err.Error(), "upstream_error")
			return
		}
		if p == protocol.Responses {
			g.history.save(scope, input, raw)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	raw = relabelResponseModel(raw, alias)
	_, _ = w.Write(raw)
}

// validRetryAfter reports whether an upstream Retry-After value is a plain
// delay-seconds or HTTP-date. Anything else is dropped instead of forwarded:
// a forwarded header value must never be able to carry arbitrary upstream
// text downstream.
func validRetryAfter(v string) bool {
	if _, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
		return true
	}
	_, err := http.ParseTime(v)
	return err == nil
}

// countingReader counts the bytes CollapseStream actually consumed, so the
// 64 MiB read limit above can be told apart from a truncated stream.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// Deadlines prevent a disconnected or stalled client from pinning an upstream
// stream. Capture only a bounded Responses stream for previous_response_id.
type streamWriter struct {
	http.ResponseWriter
	capture          bool
	externalDeadline bool
	buf              bytes.Buffer
}

func (w *streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *streamWriter) Write(b []byte) (int, error) {
	if !w.externalDeadline {
		_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(30 * time.Second))
	}
	n, err := w.ResponseWriter.Write(b)
	if w.capture {
		if w.buf.Len()+n > 8<<20 {
			w.capture = false
			w.buf.Reset()
		} else {
			_, _ = w.buf.Write(b[:n])
		}
	}
	return n, err
}
func (w *streamWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }
