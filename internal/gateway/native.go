package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"opencrabs2api/internal/httpx"
	"opencrabs2api/internal/jsonutil"
	"opencrabs2api/internal/protocol"
	"opencrabs2api/internal/upstream"
)

// nativeInference never rebuilds tool definitions, tool inputs, reasoning,
// signatures, beta fields or errors. The wire body stays byte-for-byte intact
// unless resolving an explicitly requested model alias or local response ID.
func (g *Gateway) nativeInference(w http.ResponseWriter, r *http.Request, p protocol.Protocol, id, scope string, raw []byte, input map[string]any, changed, stream bool, alias string) int {
	fail := func(status int, message, kind string) int {
		protocol.WriteError(w, p, status, message, kind, id)
		return status
	}
	if p == protocol.Responses {
		if input["background"] == true || input["conversation"] != nil {
			return fail(400, "background and shared upstream conversation storage are not supported", "invalid_request_error")
		}
		if input["previous_response_id"] != nil {
			if err := g.history.expand(scope, input); err != nil {
				return fail(400, err.Error(), "invalid_request_error")
			}
			changed = true
		}
		if hoistResponsesToolImages(input) {
			changed = true
		}
	}
	if changed {
		var err error
		raw, err = json.Marshal(input)
		if err != nil {
			return fail(400, "invalid JSON input", "invalid_request_error")
		}
	}
	fit := fitRequestImages(input, raw, g.cfg)
	raw = fit.Body
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(g.cfg.TimeoutSeconds)*time.Second)
	defer cancel()
	path := strings.TrimPrefix(r.URL.Path, "/v1")
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	// Automatic media and payload recovery (opencode v2.4.6): a media-count or
	// body-size rejection is retried with older media replaced by notes before
	// the error reaches the client and triggers its own compaction.
	resp, recovery, err := g.doWithMediaRecovery(ctx, r.Method, path, r.Header, raw, input,
		mediaSessionKey(r, input, scope), g.mediaRouteKey(jsonutil.StringAt(input, "model")))
	if err != nil {
		if r.Context().Err() != nil {
			return 499
		}
		code := 502
		var timeout net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
			code = 504
		}
		return fail(code, "OpenCrabs request failed: "+err.Error(), "api_error")
	}
	if fit.Changed || recovery.Trimmed > 0 {
		w.Header().Set("X-OpenCrabs2API-ImageFit", fmt.Sprintf("bytes=%d->%d est_tokens=%d budget=%d images=%d elided=%d retries=%d", fit.Before, recovery.SentLen, int(estimatedTokens(recovery.SentLen)), g.cfg.ImageBudgetTokens, fit.Images, fit.Elided+recovery.Trimmed, recovery.Retries))
	}
	defer resp.Body.Close()
	forwardResponseHeaders(w.Header(), resp.Header)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, err := upstream.ReadLimited(resp.Body, 4<<20)
		if err != nil {
			return fail(502, "cannot read upstream error", "api_error")
		}
		// Retain the upstream's error envelope and wording: Claude Code uses it
		// to recover from unsupported betas, thinking and tool-search features.
		for _, secret := range append(append([]string{}, g.cfg.ServerKeys...), strings.TrimPrefix(resp.Request.Header.Get("Authorization"), "Bearer ")) {
			if secret != "" {
				body = bytes.ReplaceAll(body, []byte(secret), []byte("[redacted]"))
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return resp.StatusCode
	}
	isSSE := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	if stream {
		if !isSSE {
			return fail(502, "upstream returned non-SSE for a streaming request", "api_error")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		sw := &streamWriter{ResponseWriter: w, externalDeadline: true, capture: p == protocol.Responses && input["store"] != false}
		if alias != "" {
			sw.ResponseWriter = &aliasStreamWriter{ResponseWriter: w, alias: alias}
		}
		usage, err := relayNativeStream(ctx, sw, resp.Body, p, 10*time.Second)
		g.inputTokens.Add(int64(usage.Input))
		g.outputTokens.Add(int64(usage.Output))
		if err != nil {
			if r.Context().Err() != nil {
				return 499
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return 504
			}
			return 502
		}
		if sw.capture {
			g.history.save(scope, input, completedResponse(sw.buf.Bytes()))
		}
		return resp.StatusCode
	}
	if isSSE {
		return fail(502, "upstream returned SSE for a non-streaming request", "api_error")
	}
	body, err := upstream.ReadLimited(resp.Body, 64<<20)
	if err != nil {
		return fail(502, "cannot read upstream response: "+err.Error(), "api_error")
	}
	if !json.Valid(body) {
		return fail(502, "upstream returned invalid JSON", "api_error")
	}
	usage, _ := protocol.ResponseUsage(p, body)
	g.inputTokens.Add(int64(usage.Input))
	g.outputTokens.Add(int64(usage.Output))
	if p == protocol.Responses {
		g.history.save(scope, input, body)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, err = w.Write(relabelResponseModel(body, alias))
	if err != nil {
		return 499
	}
	// Some upstreams report errors inside HTTP 200 JSON. Preserve the body but
	// count the call as failed; never synthesize a successful answer.
	var envelope map[string]any
	_ = json.Unmarshal(body, &envelope)
	if envelope["error"] != nil || jsonutil.StringAt(envelope, "status") == "failed" {
		return 502
	}
	return resp.StatusCode
}

func forwardResponseHeaders(dst, src http.Header) {
	hop := httpx.HopHeaders(src)
	for name, values := range src {
		lower := strings.ToLower(name)
		if lower == "retry-after" {
			// Only a plain delay or HTTP-date may be forwarded downstream.
			if len(values) == 1 && validRetryAfter(values[0]) {
				dst[name] = append([]string(nil), values...)
			}
			continue
		}
		if hop[lower] {
			continue
		}
		if strings.HasPrefix(lower, "anthropic-") || strings.HasPrefix(lower, "x-ratelimit-") || lower == "request-id" || lower == "x-request-id" || lower == "retry-after" || lower == "retry-after-ms" || lower == "x-should-retry" || lower == "content-type" {
			dst[name] = append([]string(nil), values...)
		}
	}
}

// hoistResponsesToolImages moves images out of Responses function_call_output
// content into a synthetic user message that follows the tool results. The
// upstream model renders images only in user messages: an input_image inside a
// tool result is not rendered and its data URI is counted as text, so a
// screenshot becomes tens of thousands of base64 tokens the model cannot see.
// Each image part is replaced by a "[tool_image call_id=... index=N]" marker
// and carried in the user message under the same marker, which is the
// convention chatToolImages already uses for Chat requests. A file-only image
// part is left untouched because it has no URL to render. It reports whether
// the input changed.
func hoistResponsesToolImages(input map[string]any) bool {
	items, ok := input["input"].([]any)
	if !ok {
		return false
	}
	changed := false
	out := make([]any, 0, len(items)+4)
	var pending []any
	flush := func() {
		if len(pending) == 0 {
			return
		}
		out = append(out, map[string]any{"type": "message", "role": "user", "content": pending})
		pending = nil
	}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok || jsonutil.StringAt(item, "type") != "function_call_output" {
			flush()
			out = append(out, raw)
			continue
		}
		parts, ok := item["output"].([]any)
		if !ok {
			out = append(out, raw)
			continue
		}
		callID := strconv.Quote(jsonutil.StringAt(item, "call_id"))
		newParts := make([]any, 0, len(parts))
		var images []any
		for _, partRaw := range parts {
			part, _ := partRaw.(map[string]any)
			if jsonutil.StringAt(part, "type") != "input_image" || jsonutil.StringAt(part, "image_url") == "" {
				newParts = append(newParts, partRaw)
				continue
			}
			images = append(images, partRaw)
			newParts = append(newParts, map[string]any{
				"type": "input_text",
				"text": fmt.Sprintf("[tool_image call_id=%s index=%d] attached in the following user message", callID, len(images)),
			})
		}
		if len(images) == 0 {
			out = append(out, raw)
			continue
		}
		changed = true
		copied := make(map[string]any, len(item))
		for k, v := range item {
			copied[k] = v
		}
		copied["output"] = newParts
		out = append(out, copied)
		for i, image := range images {
			pending = append(pending, map[string]any{
				"type": "input_text",
				"text": fmt.Sprintf("[tool_image call_id=%s index=%d]", callID, i+1),
			})
			pending = append(pending, image)
		}
	}
	flush()
	if changed {
		input["input"] = out
	}
	return changed
}
