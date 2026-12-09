package gateway

// Tests for the opencode v2.4.6 media/payload recovery port. Cases mirror the
// TypeScript behavior: message parsing, trigger/target hysteresis, failure
// classification and the trim-and-retry loop against an httptest upstream.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"opencrabs2api/internal/config"
	"opencrabs2api/internal/upstream"
)

func TestParseMediaCountLimit(t *testing.T) {
	cases := []struct {
		message string
		kinds   []mediaKind
		max     int
		hasMax  bool
	}{
		{"At most 4 images are allowed", []mediaKind{mediaImage}, 4, true},
		{"The request contains 5 images, exceeding the maximum of 3", []mediaKind{mediaImage}, 3, true},
		{"a request may include one image", []mediaKind{mediaImage}, 1, true},
		{"limit (3)", mediaKindOrder, 3, true},
		{"Too many media files", mediaKindOrder, 0, false},
		{"too_many_pdfs", []mediaKind{mediaPDF}, 0, false},
	}
	for _, tc := range cases {
		got := parseMediaCountLimit(tc.message)
		if got.hasMax != tc.hasMax || got.max != tc.max {
			t.Fatalf("%q: max = %d/%v, want %d/%v", tc.message, got.max, got.hasMax, tc.max, tc.hasMax)
		}
		if len(got.kinds) != len(tc.kinds) {
			t.Fatalf("%q: kinds = %v, want %v", tc.message, got.kinds, tc.kinds)
		}
		for index, kind := range tc.kinds {
			if got.kinds[index] != kind {
				t.Fatalf("%q: kinds = %v, want %v", tc.message, got.kinds, tc.kinds)
			}
		}
	}
}

func TestBoundCutHysteresis(t *testing.T) {
	// trigger 5, target 3: the removed prefix only moves once the window fills.
	sizes := func(count int) []int {
		out := make([]int, count)
		for index := range out {
			out[index] = 1
		}
		return out
	}
	trigger := mediaBudget{bytes: unboundedMediaBudget, count: 5}
	target := mediaBudget{bytes: unboundedMediaBudget, count: 3}
	// The kept suffix is 3..5 items (target..trigger): it only trims when the
	// trigger window fills, which keeps the prompt-cache prefix stable.
	for count, want := range map[int]int{5: 0, 6: 3, 7: 3, 8: 3, 9: 6, 10: 6} {
		if got := boundCut(sizes(count), trigger, target); got != want {
			t.Fatalf("boundCut(%d) = %d, want %d", count, got, want)
		}
	}
	// The kept suffix always ends at the newest item.
	cut := boundCut(sizes(8), trigger, target)
	if 8-cut != 5 {
		t.Fatalf("kept %d items, want 5", 8-cut)
	}
}

func TestMediaLimitsRecordCountFailure(t *testing.T) {
	var limits mediaLimits
	sent := map[mediaKind]int{mediaImage: 5}
	if !limits.recordCountFailure("session", "route", "At most 3 images are allowed", sent) {
		t.Fatal("explicit cap should shrink the next request")
	}
	bounds := limits.bounds("session", "route")
	window, ok := bounds.Counts[mediaImage]
	if !ok || window.Trigger != 3 || window.Target != 2 {
		t.Fatalf("window = %+v, want trigger 3 target 2", window)
	}
	// The same rejection again must not keep lowering the cap.
	if !limits.recordCountFailure("session", "route", "At most 3 images are allowed", sent) {
		t.Fatal("reuse should still report a shrinking retry")
	}
	if bounds := limits.bounds("session", "route"); bounds.Counts[mediaImage].Trigger != 3 {
		t.Fatalf("cap drifted to %d", bounds.Counts[mediaImage].Trigger)
	}
	// A per-turn cap stays scoped to the session; an explicit shared cap also
	// applies to other sessions on the same route.
	var shared mediaLimits
	shared.recordCountFailure("session-a", "route", "At most 5 images are allowed", map[mediaKind]int{mediaImage: 6})
	shared.recordCountFailure("session-b", "route", "At most 2 images per turn", map[mediaKind]int{mediaImage: 4})
	if bounds := shared.bounds("session-a", "route"); bounds == nil || bounds.Counts[mediaImage].Trigger != 5 {
		t.Fatalf("route cap changed by a per-turn limit: %+v", bounds)
	}
	if bounds := shared.bounds("session-b", "route"); bounds == nil || bounds.Counts[mediaImage].Trigger != 2 {
		t.Fatalf("per-turn cap not recorded: %+v", bounds)
	}
	// Without a numeric cap the count halves: 5 -> 2.
	var halving mediaLimits
	halving.recordCountFailure("session", "route", "Too many images", sent)
	if bounds := halving.bounds("session", "route"); bounds.Counts[mediaImage].Trigger != 2 {
		t.Fatalf("halved cap = %d, want 2", bounds.Counts[mediaImage].Trigger)
	}
}

func TestMediaLimitsRecordPayloadFailure(t *testing.T) {
	var limits mediaLimits
	if !limits.recordPayloadFailure("session", "route", 1000) {
		t.Fatal("payload failure should tighten the byte budget")
	}
	bounds := limits.bounds("session", "route")
	if bounds.TotalBytes == nil || bounds.TotalBytes.Trigger != 999 || bounds.TotalBytes.Target != 499 {
		t.Fatalf("totalBytes = %+v, want trigger 999 target 499", bounds.TotalBytes)
	}
	limits.recordPayloadFailure("session", "route", 800)
	if bounds := limits.bounds("session", "route"); bounds.TotalBytes.Trigger != 799 {
		t.Fatalf("totalBytes trigger = %d, want 799", bounds.TotalBytes.Trigger)
	}
	if limits.recordPayloadFailure("session", "route", 0) {
		t.Fatal("no media bytes means nothing to recover")
	}
}

func TestApplyMediaBoundsElidesOldest(t *testing.T) {
	message := func(uris ...string) map[string]any {
		content := []any{}
		for index, uri := range uris {
			content = append(content, map[string]any{"type": "input_image", "image_url": uri})
			content = append(content, map[string]any{"type": "input_text", "text": "turn " + string(rune('a'+index))})
		}
		return map[string]any{"model": "m", "input": []any{map[string]any{"type": "message", "role": "user", "content": content}}}
	}
	input := message("data:image/png;base64,AAAA", "data:image/png;base64,BBBB", "data:image/png;base64,CCCC")
	bounds := &mediaBounds{Counts: map[mediaKind]mediaWindow{mediaImage: {Trigger: 2, Target: 1}}}
	elided, changed := applyMediaBounds(input, bounds)
	if !changed || elided != 2 {
		t.Fatalf("elided = %d changed = %v, want 2 true", elided, changed)
	}
	slots := collectMediaSlots(input)
	if len(slots) != 1 || slots[0].part["type"] != "input_image" {
		t.Fatalf("kept %d inline images, want the newest one", len(slots))
	}
	parts := recoveryParts(input)
	if text, _ := parts[0]["text"].(string); text != imageRemovedText {
		t.Fatalf("oldest image note = %q", text)
	}
	if text, _ := parts[2]["text"].(string); text != imageRemovedText {
		t.Fatalf("middle image note = %q", text)
	}
	if parts[4]["type"] != "input_image" {
		t.Fatal("newest image must survive")
	}
}

func TestClassifyUpstreamFailure(t *testing.T) {
	user413 := []byte(`{"error":{"message":"unexpected status 413 Payload Too Large: estimated input of 434372 tokens is at or above the 400000 token ceiling, url: http://127.0.0.1:18735/v1/responses, request id: req_2f29bea3f5392d1eb0f62290"}}`)
	cases := []struct {
		name   string
		status int
		body   string
		want   failureClass
	}{
		{"user 413", 413, string(user413), failurePayloadTooLarge},
		{"anthropic request_too_large", 413, `{"error":{"code":"request_too_large","message":"Request exceeds the maximum size"}}`, failurePayloadTooLarge},
		{"bare 413", 413, `{"error":{"message":"something went wrong"}}`, failurePayloadTooLarge},
		{"context_length_exceeded code", 400, `{"error":{"code":"context_length_exceeded","message":"no"}}`, failureContextOverflow},
		{"overflow phrase", 400, `{"error":{"message":"This model's maximum context length is 8192 tokens"}}`, failureContextOverflow},
		{"token 413 stays overflow", 413, `{"error":{"message":"input is too long for the requested model"}}`, failureContextOverflow},
		{"media code", 400, `{"error":{"code":"too_many_images","message":"Too many images"}}`, failureMediaLimit},
		{"media phrase", 400, `{"error":{"message":"a request may include one image"}}`, failureMediaLimit},
		{"media guard", 400, `{"error":{"message":"too many images tokens"}}`, failureUnknown},
		{"429 is not media", 429, `{"error":{"message":"too many images"}}`, failureUnknown},
		{"throttled 429 is not overflow", 429, `{"error":{"message":"too many tokens processed"}}`, failureUnknown},
		{"unrelated 500", 500, `{"error":{"message":"boom"}}`, failureUnknown},
	}
	for _, tc := range cases {
		if got := classifyUpstreamFailure(tc.status, []byte(tc.body)); got.Class != tc.want {
			t.Fatalf("%s: class = %d, want %d (message %q)", tc.name, got.Class, tc.want, got.Message)
		}
	}
}

func TestProviderErrorMessageLayouts(t *testing.T) {
	cases := map[string]string{
		`{"error":{"message":"a"}}`:                 "a",
		`{"error":"b"}`:                             "b",
		`{"message":"c"}`:                           "c",
		`{"Message":"d"}`:                           "d",
		`{"detail":"e"}`:                            "e",
		`{"errors":[{"message":"f"}]}`:              "f",
		`{"error":{"code":"x","message":"nested"}}`: "nested",
		`not json`:                                  "",
		`{"error":{"message":"   whitespace   "}}`:  "whitespace",
	}
	for body, want := range cases {
		if got := providerErrorMessage([]byte(body)); got != want {
			t.Fatalf("providerErrorMessage(%q) = %q, want %q", body, got, want)
		}
	}
}

func newRecoveryGateway(t *testing.T, server *httptest.Server) *Gateway {
	t.Helper()
	t.Setenv("OPENCRABS_API_KEY", "test-token")
	cfg := config.Config{BaseURL: server.URL}
	return &Gateway{cfg: cfg, up: upstream.New(cfg)}
}

func imageURI(payload string) string {
	return "data:image/png;base64," + payload
}

func recoveryParts(input map[string]any) []map[string]any {
	messages, _ := input["input"].([]any)
	if len(messages) == 0 {
		return nil
	}
	message, _ := messages[0].(map[string]any)
	content, _ := message["content"].([]any)
	parts := make([]map[string]any, 0, len(content))
	for _, item := range content {
		part, _ := item.(map[string]any)
		parts = append(parts, part)
	}
	return parts
}

func recoveryInput(uris ...string) map[string]any {
	content := []any{}
	for _, uri := range uris {
		content = append(content, map[string]any{"type": "input_image", "image_url": uri})
	}
	return map[string]any{
		"model": "test-model",
		"input": []any{map[string]any{"type": "message", "role": "user", "content": content}},
	}
}

func TestDoWithMediaRecoveryTrimsAndRetries(t *testing.T) {
	var requests atomic.Int32
	var firstBytes, secondBytes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch requests.Add(1) {
		case 1:
			firstBytes = len(body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"error":{"message":"unexpected status 413 Payload Too Large: estimated input of 434372 tokens is at or above the 400000 token ceiling"}}`))
		default:
			secondBytes = len(body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"resp_1","output":[]}`))
		}
	}))
	defer server.Close()

	g := newRecoveryGateway(t, server)
	payload := strings.Repeat("A", 200_000)
	input := recoveryInput(imageURI(payload+"a"), imageURI(payload+"b"), imageURI(payload+"c"))
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	resp, out, err := g.doWithMediaRecovery(context.Background(), http.MethodPost, "/responses", nil, raw, input, "session", g.mediaRouteKey("test-model"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if out.Retries != 1 || out.Trimmed == 0 {
		t.Fatalf("outcome = %+v, want one retry with trims", out)
	}
	if secondBytes >= firstBytes {
		t.Fatalf("retry body %d bytes is not smaller than %d", secondBytes, firstBytes)
	}
	if slots := collectMediaSlots(input); len(slots) != 1 || slots[0].part["type"] != "input_image" {
		t.Fatalf("kept %d inline images, want the newest one", len(slots))
	}
	parts := recoveryParts(input)
	if text, _ := parts[0]["text"].(string); text != imageRemovedText {
		t.Fatalf("oldest image note = %q", text)
	}
	if parts[2]["type"] != "input_image" {
		t.Fatal("newest image must survive the retry")
	}
	// The learned byte cap applies to the next request without a rejection.
	next := recoveryInput(imageURI(payload+"a"), imageURI(payload+"b"), imageURI(payload+"c"))
	nextRaw, _ := json.Marshal(next)
	if _, nextOut, err := g.doWithMediaRecovery(context.Background(), http.MethodPost, "/responses", nil, nextRaw, next, "session", g.mediaRouteKey("test-model")); err != nil {
		t.Fatal(err)
	} else if nextOut.Retries != 0 || nextOut.Trimmed == 0 {
		t.Fatalf("second turn outcome = %+v, want pre-applied trim without retry", nextOut)
	}
}

// Adopted from opencode2api 14faec7: when a retry dies in transport, the
// latest buffered HTTP failure is returned instead of a generic transport
// error, so the client still sees the real upstream status and body.
func TestDoWithMediaRecoveryKeepsLastHTTPResponseOnTransportError(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if requests.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"error":{"message":"Payload Too Large: request body is too large"}}`))
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		conn, _, err := hijacker.Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer server.Close()

	g := newRecoveryGateway(t, server)
	payload := strings.Repeat("A", 200_000)
	input := recoveryInput(imageURI(payload+"a"), imageURI(payload+"b"), imageURI(payload+"c"))
	raw, _ := json.Marshal(input)
	resp, out, err := g.doWithMediaRecovery(context.Background(), http.MethodPost, "/responses", nil, raw, input, "session", g.mediaRouteKey("test-model"))
	if err != nil {
		t.Fatalf("err = %v, want preserved 413 response", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want preserved 413", resp.StatusCode)
	}
	if out.Retries != 1 {
		t.Fatalf("retries = %d, want 1", out.Retries)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "Payload Too Large") {
		t.Fatalf("preserved body = %q", body)
	}
}

func TestDoWithMediaRecoveryStopsAfterLimit(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"error":{"message":"Payload Too Large: request body is too large"}}`))
	}))
	defer server.Close()

	g := newRecoveryGateway(t, server)
	payload := strings.Repeat("A", 200_000)
	input := recoveryInput(imageURI(payload+"a"), imageURI(payload+"b"), imageURI(payload+"c"))
	raw, _ := json.Marshal(input)
	resp, out, err := g.doWithMediaRecovery(context.Background(), http.MethodPost, "/responses", nil, raw, input, "session", g.mediaRouteKey("test-model"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", resp.StatusCode)
	}
	if got := int(requests.Load()); got > maxMediaRecoveries+1 {
		t.Fatalf("%d requests, want at most %d", got, maxMediaRecoveries+1)
	}
	if out.Retries > maxMediaRecoveries {
		t.Fatalf("%d retries, want at most %d", out.Retries, maxMediaRecoveries)
	}
}

func TestDoWithMediaRecoveryForwardsNonMediaErrors(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid request: bad tool schema"}}`))
	}))
	defer server.Close()

	g := newRecoveryGateway(t, server)
	input := recoveryInput(imageURI("data:image/png;base64,AAAA"))
	raw, _ := json.Marshal(input)
	resp, out, err := g.doWithMediaRecovery(context.Background(), http.MethodPost, "/responses", nil, raw, input, "session", g.mediaRouteKey("test-model"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if requests != 1 || out.Retries != 0 {
		t.Fatalf("requests = %d retries = %d, want 1/0", requests, out.Retries)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "bad tool schema") {
		t.Fatalf("error body not preserved: %s", body)
	}
}
