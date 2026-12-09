// Package gemini implements single-speaker TTS using Google's generateContent API.
package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"opencrabs2api/internal/protocol"
)

const (
	apiBase          = "https://generativelanguage.googleapis.com/v1beta/models/"
	maxResponseBytes = 48 << 20 // Includes base64 for up to ~11 minutes of 24 kHz PCM.
)

var ErrKeyUnavailable = errors.New("Gemini API key file is missing, unreadable, or empty")

var structuredModels = []string{"gemini-3.8-flash-lite-tts", "gemini-3.8-flash-tts"}
var previewModels = []string{"gemini-3.1-flash-tts-preview", "gemini-2.5-flash-preview-tts", "gemini-2.5-pro-preview-tts"}

// Models lists the model IDs for which this client implements Google's wire format.
func Models() []string {
	return slices.Concat(structuredModels, previewModels)
}

type Error struct {
	Status     int
	Message    string
	RetryAfter string
}

func (e *Error) Error() string {
	return fmt.Sprintf("Gemini returned HTTP %d: %s", e.Status, e.Message)
}

func (e *Error) SpeechHTTPStatus() (int, string) {
	return e.Status, e.RetryAfter
}

type Client struct {
	http    *http.Client
	keyFile string
	slots   chan struct{}
}

func New(proxy, keyFile string, maxConcurrent int) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if proxy != "" {
		u, err := url.Parse(proxy)
		transport.Proxy = func(*http.Request) (*url.URL, error) { return u, err }
	}
	return &Client{
		http: &http.Client{
			Transport: transport, Timeout: 5 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		keyFile: keyFile,
		slots:   make(chan struct{}, max(1, maxConcurrent)),
	}
}

// PCM returns one complete clip in mono, signed 16-bit little-endian PCM at 24 kHz.
func (c *Client) PCM(ctx context.Context, model, voice, instructions, text string) ([]byte, error) {
	pcm, _, err := c.PCMWithUsage(ctx, model, voice, instructions, text)
	return pcm, err
}

// PCMWithUsage also returns the upstream token counts when available.
func (c *Client) PCMWithUsage(ctx context.Context, model, voice, instructions, text string) ([]byte, *protocol.Usage, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil, errors.New("Gemini TTS requires a non-empty transcript")
	}
	body, err := speechRequest(model, voice, instructions, text)
	if err != nil {
		return nil, nil, err
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	key, err := readKey(c.keyFile)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiBase+model+":generateContent", bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", key)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, responseError(resp, key)
	}
	raw, err := readLimited(resp.Body, maxResponseBytes)
	if err != nil {
		return nil, nil, err
	}
	return decodeClip(raw)
}

func readKey(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", ErrKeyUnavailable
	}
	defer f.Close()
	b, err := readLimited(f, 4096)
	if err != nil {
		return "", ErrKeyUnavailable
	}
	key := strings.TrimSpace(strings.TrimPrefix(string(b), "\uFEFF"))
	if key == "" || strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return "", ErrKeyUnavailable
	}
	return key, nil
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("Gemini response exceeds size limit")
	}
	return b, nil
}

func speechRequest(model, voice, instructions, text string) ([]byte, error) {
	if voice == "" {
		voice = "Kore"
	}
	part := map[string]any{"text": text}
	generation := map[string]any{"responseModalities": []string{"AUDIO"}}
	var voiceConfig map[string]any
	switch {
	case slices.Contains(structuredModels, model):
		voiceConfig = map[string]any{"voice": voice}
		generation["responseFormat"] = map[string]any{"audio": map[string]any{"mimeType": "AUDIO_L16", "sampleRate": 24000}}
		if instructions != "" {
			part["speech_metadata"] = map[string]string{"style": instructions}
		}
	case slices.Contains(previewModels, model):
		voiceConfig = map[string]any{"prebuiltVoiceConfig": map[string]string{"voiceName": voice}}
		prompt := "Read the following transcript aloud verbatim."
		if instructions != "" {
			prompt += "\nDelivery instructions: " + instructions
		}
		part["text"] = prompt + "\n\nTranscript:\n" + text
	default:
		return nil, fmt.Errorf("unsupported Gemini TTS model %q", model)
	}
	generation["speechConfig"] = map[string]any{"voiceConfig": voiceConfig}
	return json.Marshal(map[string]any{
		"contents":         []any{map[string]any{"role": "user", "parts": []any{part}}},
		"generationConfig": generation,
	})
}

func responseError(resp *http.Response, key string) error {
	e := &Error{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode), RetryAfter: resp.Header.Get("Retry-After")}
	var envelope struct {
		Error struct {
			Message string
			Details []struct {
				Type       string `json:"@type"`
				RetryDelay string
			}
		}
	}
	b, err := readLimited(resp.Body, 64<<10)
	if err != nil || json.Unmarshal(b, &envelope) != nil {
		return e
	}
	if msg := strings.TrimSpace(envelope.Error.Message); msg != "" {
		msg = strings.ReplaceAll(msg, key, "[redacted]")
		if len(msg) > 512 {
			msg = strings.ToValidUTF8(msg[:512], "") + "…"
		}
		e.Message = msg
	}
	if e.RetryAfter == "" {
		for _, detail := range envelope.Error.Details {
			if detail.Type == "type.googleapis.com/google.rpc.RetryInfo" {
				if d, err := time.ParseDuration(detail.RetryDelay); err == nil && d > 0 {
					seconds := (d-1)/time.Second + 1
					e.RetryAfter = strconv.FormatInt(int64(seconds), 10)
					break
				}
			}
		}
	}
	return e
}

func decodeClip(raw []byte) ([]byte, *protocol.Usage, error) {
	var response struct {
		PromptFeedback struct{ BlockReason string }
		UsageMetadata  json.RawMessage
		Candidates     []struct {
			FinishReason string
			Content      struct {
				Parts []struct {
					InlineData *struct {
						MimeType string
						Data     []byte
					}
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, nil, fmt.Errorf("invalid Gemini speech response: %w", err)
	}
	if reason := response.PromptFeedback.BlockReason; reason != "" && reason != "BLOCK_REASON_UNSPECIFIED" {
		return nil, nil, fmt.Errorf("Gemini blocked this transcript (%s)", reason)
	}
	if len(response.Candidates) == 0 {
		return nil, nil, errors.New("Gemini returned no speech candidate")
	}
	candidate := response.Candidates[0]
	if candidate.FinishReason != "STOP" {
		return nil, nil, fmt.Errorf("Gemini speech did not complete (finish reason %q)", candidate.FinishReason)
	}
	var pcm []byte
	for _, part := range candidate.Content.Parts {
		audio := part.InlineData
		if audio == nil {
			continue
		}
		kind, params, err := mime.ParseMediaType(audio.MimeType)
		if err != nil || kind != "audio/l16" || (params["rate"] != "" && params["rate"] != "24000") ||
			(params["channels"] != "" && params["channels"] != "1") || (params["codec"] != "" && !strings.EqualFold(params["codec"], "pcm")) {
			return nil, nil, fmt.Errorf("unexpected Gemini PCM format %q", audio.MimeType)
		}
		pcm = append(pcm, audio.Data...)
	}
	if len(pcm) == 0 || len(pcm)%2 != 0 {
		return nil, nil, errors.New("Gemini returned empty or incomplete PCM")
	}
	return pcm, speechUsage(response.UsageMetadata), nil
}

func speechUsage(raw json.RawMessage) *protocol.Usage {
	var m struct {
		PromptTokenCount, CandidatesTokenCount, TotalTokenCount *int32
		ToolUsePromptTokenCount, ThoughtsTokenCount             int32
	}
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil || m.PromptTokenCount == nil || m.CandidatesTokenCount == nil || m.TotalTokenCount == nil {
		return nil
	}
	if *m.PromptTokenCount < 0 || *m.CandidatesTokenCount < 0 || m.ToolUsePromptTokenCount < 0 || m.ThoughtsTokenCount < 0 {
		return nil
	}
	input := int64(*m.PromptTokenCount) + int64(m.ToolUsePromptTokenCount)
	output := int64(*m.CandidatesTokenCount) + int64(m.ThoughtsTokenCount)
	if input+output != int64(*m.TotalTokenCount) {
		return nil
	}
	return &protocol.Usage{Input: int(input), Output: int(output), Total: int(*m.TotalTokenCount), Reasoning: int(m.ThoughtsTokenCount)}
}
