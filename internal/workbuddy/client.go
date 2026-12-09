// Package workbuddy relays WorkBuddy's internal read-aloud endpoint as a
// normal speech API. The endpoint is not a public service: it expects the
// desktop client's headers and a WorkBuddy bearer token. The same account's
// CodeBuddy CLI auth file holds a plaintext token, which is read on every
// request so a refreshed login is picked up without a restart.
package workbuddy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"opencrabs2api/internal/config"
)

const userAgent = "WorkBuddy/5.9.4"

var (
	ErrDisabled = errors.New("WorkBuddy TTS is disabled")
	ErrAuth     = errors.New("WorkBuddy credential is unavailable")
	ErrNoSpeech = errors.New("input contains nothing that can be read aloud")
)

// Error is a non-200 reply from the speech endpoint.
type Error struct {
	Status     int
	Message    string
	RetryAfter string
}

func (e *Error) Error() string {
	return fmt.Sprintf("WorkBuddy returned HTTP %d: %s", e.Status, e.Message)
}

func (e *Error) SpeechHTTPStatus() (int, string) { return e.Status, e.RetryAfter }

// Result is one synthesized document.
type Result struct {
	Audio  []byte
	Model  string
	Voice  string
	Chunks int
}

type Client struct {
	cfg  config.TTSConfig
	http *http.Client
	sem  chan struct{}
}

// New builds a client with an explicit proxy. The transport never reads
// HTTP(S)_PROXY: the relay must use the configured proxy or a direct route,
// never an ambient environment value.
func New(c config.TTSConfig) *Client {
	t := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: time.Duration(c.TimeoutSeconds) * time.Second,
		MaxIdleConnsPerHost:   4,
	}
	if c.Proxy != "" {
		if u, err := url.Parse(c.Proxy); err == nil && u.Host != "" {
			t.Proxy = http.ProxyURL(u)
		}
	}
	max := c.MaxConcurrent
	if max < 1 {
		max = 1
	}
	return &Client{
		cfg:  c,
		http: &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		sem:  make(chan struct{}, max),
	}
}

// Synthesize sanitizes text, splits it into endpoint-sized chunks, and returns
// one audio stream in mp3, pcm, or wav at the configured sample rate.
func (c *Client) Synthesize(ctx context.Context, text, format string) (Result, error) {
	return c.SynthesizeWithSampleRate(ctx, text, format, c.cfg.SampleRate)
}

// SynthesizeWithSampleRate behaves like Synthesize while allowing callers such
// as the WebSocket read-aloud bridge to honor a client-negotiated PCM rate.
func (c *Client) SynthesizeWithSampleRate(ctx context.Context, text, format string, sampleRate int) (Result, error) {
	return c.synthesize(ctx, text, format, sampleRate, false, nil)
}

// StreamPCM forwards whole 16-bit samples as upstream deltas arrive, in order.
func (c *Client) StreamPCM(ctx context.Context, text string, sampleRate int, first bool, emit func([]byte) error) error {
	_, err := c.synthesize(ctx, text, "pcm", sampleRate, first, emit)
	if errors.Is(err, ErrNoSpeech) {
		return nil
	}
	return err
}

func (c *Client) prepareText(text string, preserveParagraphs bool) (string, error) {
	if !c.cfg.Enabled {
		return "", ErrDisabled
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("input is empty")
	}
	if n := utf8.RuneCountInString(text); n > c.cfg.MaxInputRunes {
		return "", fmt.Errorf("input has %d characters; the limit is %d", n, c.cfg.MaxInputRunes)
	}
	if c.cfg.Sanitize {
		text = sanitize(text, preserveParagraphs)
	}
	if strings.TrimSpace(text) == "" {
		return "", ErrNoSpeech
	}
	return text, nil
}

func (c *Client) synthesize(ctx context.Context, text, format string, sampleRate int, first bool, emit func([]byte) error) (Result, error) {
	text, err := c.prepareText(text, false)
	if err != nil {
		return Result{}, err
	}
	if sampleRate <= 0 {
		sampleRate = c.cfg.SampleRate
	}
	chunks := ReadAloudChunks(text, c.cfg.ChunkRunes, first)
	if len(chunks) == 0 {
		return Result{}, ErrNoSpeech
	}
	token, uid, err := c.credentials()
	if err != nil {
		return Result{}, err
	}
	upstreamFormat := format
	if format == "wav" {
		upstreamFormat = "pcm"
	}
	if emit != nil {
		return Result{}, c.streamPCMChunks(ctx, chunks, token, uid, sampleRate, emit)
	}
	type outcome struct {
		data []byte
	}
	outcomes := make([]outcome, len(chunks))
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var once sync.Once
	var firstErr error
	for i, chunk := range chunks {
		wg.Add(1)
		go func(i int, chunk string) {
			defer wg.Done()
			data, err := c.speak(runCtx, token, uid, chunk, upstreamFormat, sampleRate, nil)
			if err != nil {
				once.Do(func() {
					firstErr = fmt.Errorf("chunk %d/%d: %w", i+1, len(chunks), err)
					cancel()
				})
				return
			}
			outcomes[i] = outcome{data: data}
		}(i, chunk)
	}
	wg.Wait()
	if firstErr != nil {
		return Result{}, firstErr
	}
	var audio bytes.Buffer
	for _, result := range outcomes {
		data := result.data
		if upstreamFormat == "mp3" {
			data = trimMP3(data)
		}
		audio.Write(data)
	}
	result := Result{Audio: audio.Bytes(), Model: c.cfg.Model, Voice: c.cfg.Voice, Chunks: len(chunks)}
	if result.Audio == nil {
		return Result{}, errors.New("upstream returned no audio")
	}
	if format == "wav" {
		result.Audio = wavFromPCM(result.Audio, sampleRate, 1, 16)
	}
	return result, nil
}

func (c *Client) speak(ctx context.Context, token, uid, text, format string, sampleRate int, emit func([]byte) error) ([]byte, error) {
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	payload := struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
		Speech struct {
			Input          string `json:"input"`
			Voice          string `json:"voice"`
			ResponseFormat string `json:"response_format"`
			SampleRate     int    `json:"sample_rate"`
		} `json:"speech"`
	}{Model: c.cfg.Model, Stream: true}
	payload.Speech.Input = text
	payload.Speech.Voice = c.cfg.Voice
	payload.Speech.ResponseFormat = format
	payload.Speech.SampleRate = sampleRate
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(c.cfg.TimeoutSeconds) * time.Second
	if emit == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	} else {
		// A full reply can legitimately play for longer than ten minutes.
		// The caller controls cancellation, and a stalled provider times out.
		streamCtx, stop := context.WithCancelCause(ctx)
		defer stop(nil)
		ctx = streamCtx
		idle := time.AfterFunc(timeout, func() { stop(context.DeadlineExceeded) })
		defer idle.Stop()
		send := emit
		emit = func(pcm []byte) error {
			// A full prefetch buffer waits for the previous paragraph. Count
			// idle network time only while we are reading the upstream stream.
			idle.Stop()
			err := send(pcm)
			idle.Reset(timeout)
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("X-IDE-Type", "WorkBuddy")
	req.Header.Set("X-IDE-Name", "WorkBuddy")
	req.Header.Set("X-Request-ID", newUUID())
	req.Header.Set("X-Conversation-ID", newUUID())
	req.Header.Set("X-Conversation-Request-ID", newUUID())
	req.Header.Set("X-Conversation-Message-ID", newUUID())
	if uid != "" {
		req.Header.Set("X-User-Id", uid)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, &Error{Status: resp.StatusCode, Message: upstreamMessage(raw), RetryAfter: resp.Header.Get("Retry-After")}
	}
	data, err := readAudio(resp.Body, emit)
	if err != nil && ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	return data, err
}

func readAudio(r io.Reader, emit func([]byte) error) ([]byte, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 32<<10), 8<<20)
	var audio bytes.Buffer
	var carry []byte
	var emitted, complete bool
events:
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			complete = true
			break
		}
		var event struct {
			Type  string `json:"type"`
			Audio struct {
				Data string `json:"data"`
			} `json:"audio"`
			Message string `json:"message"`
			Msg     string `json:"msg"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			if emit != nil {
				return nil, fmt.Errorf("invalid speech event: %w", err)
			}
			continue
		}
		switch event.Type {
		case "speech.audio.delta":
			if event.Audio.Data == "" {
				continue
			}
			chunk, err := base64.StdEncoding.DecodeString(event.Audio.Data)
			if err != nil {
				return nil, fmt.Errorf("decode audio chunk: %w", err)
			}
			if emit == nil {
				audio.Write(chunk)
				continue
			}
			if len(carry) != 0 {
				chunk = append(carry, chunk...)
				carry = nil
			}
			if len(chunk)%2 != 0 {
				carry = []byte{chunk[len(chunk)-1]}
				chunk = chunk[:len(chunk)-1]
			}
			if len(chunk) > 0 {
				if err := emit(chunk); err != nil {
					return nil, err
				}
				emitted = true
			}
		case "speech.audio.done":
			complete = true
			break events
		case "error":
			message := event.Message
			if message == "" {
				message = event.Msg
			}
			if message == "" {
				message = "upstream speech error"
			}
			return nil, errors.New(message)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read speech stream: %w", err)
	}
	if emit != nil {
		if !complete || len(carry) > 0 {
			return nil, fmt.Errorf("incomplete PCM speech stream: %w", io.ErrUnexpectedEOF)
		}
		if !emitted {
			return nil, errors.New("upstream returned no audio")
		}
		return nil, nil
	}
	if audio.Len() == 0 {
		return nil, errors.New("upstream returned no audio")
	}
	return audio.Bytes(), nil
}

func upstreamMessage(raw []byte) string {
	var body struct {
		Code    int    `json:"code"`
		Msg     string `json:"msg"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &body) == nil {
		if body.Msg != "" {
			return body.Msg
		}
		if body.Message != "" {
			return body.Message
		}
	}
	message := strings.TrimSpace(string(raw))
	if len(message) > 300 {
		message = message[:300] + "…"
	}
	if message == "" {
		message = "empty response"
	}
	return message
}

func (c *Client) credentials() (string, string, error) {
	raw, err := os.ReadFile(c.cfg.AuthFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", fmt.Errorf("%w: the CodeBuddy auth file does not exist; sign in with CodeBuddy first", ErrAuth)
		}
		return "", "", fmt.Errorf("%w: %v", ErrAuth, err)
	}
	var file struct {
		Auth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"`
		} `json:"auth"`
		Account struct {
			UID string `json:"uid"`
		} `json:"account"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return "", "", fmt.Errorf("%w: cannot parse the CodeBuddy auth file", ErrAuth)
	}
	token := strings.TrimSpace(file.Auth.AccessToken)
	if token == "" {
		return "", "", fmt.Errorf("%w: the CodeBuddy auth file contains no access token", ErrAuth)
	}
	if file.Auth.ExpiresAt > 0 && time.Now().UnixMilli() >= file.Auth.ExpiresAt {
		return "", "", fmt.Errorf("%w: the access token expired at %s; run CodeBuddy to refresh it", ErrAuth, time.UnixMilli(file.Auth.ExpiresAt).Format(time.RFC3339))
	}
	return token, file.Account.UID, nil
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// trimID3 drops an ID3v2 tag so concatenated MP3 chunks keep a single header.
func trimID3(data []byte) []byte {
	if len(data) < 10 || string(data[:3]) != "ID3" {
		return data
	}
	size := int(data[6]&0x7f)<<21 | int(data[7]&0x7f)<<14 | int(data[8]&0x7f)<<7 | int(data[9]&0x7f)
	end := 10 + size
	if data[5]&0x10 != 0 {
		end += 10
	}
	if end < 0 || end > len(data) {
		return data
	}
	return data[end:]
}

var (
	bitrateV1 = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
	bitrateV2 = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
	sampleV1  = [3]int{44100, 48000, 32000}
	sampleV2  = [3]int{22050, 24000, 16000}
	sampleV25 = [3]int{11025, 12000, 8000}
)

// trimMP3 removes an ID3 tag and any incomplete trailing frame. Each response
// is a complete MP3 stream whose last frame can be cut short; concatenating
// that partial frame with the next stream makes decoders drop a packet at the
// seam, so only whole frames are kept.
func trimMP3(data []byte) []byte {
	data = trimID3(data)
	offset, last := 0, 0
	for offset+4 <= len(data) {
		size := mp3FrameSize(data[offset:])
		if size <= 0 {
			break
		}
		offset += size
		last = offset
	}
	if last == 0 {
		return data
	}
	return data[:last]
}

func mp3FrameSize(b []byte) int {
	if len(b) < 4 || b[0] != 0xFF || b[1]&0xE0 != 0xE0 {
		return 0
	}
	version := (b[1] >> 3) & 3 // 3 = MPEG1, 2 = MPEG2, 0 = MPEG2.5
	layer := (b[1] >> 1) & 3   // 1 = Layer III
	if version == 1 || layer != 1 {
		return 0
	}
	bitrateIndex := int(b[2] >> 4)
	sampleIndex := int((b[2] >> 2) & 3)
	padding := int((b[2] >> 1) & 1)
	if bitrateIndex == 0 || bitrateIndex == 15 || sampleIndex == 3 {
		return 0
	}
	var bitrate, sampleRate, coefficient int
	switch version {
	case 3:
		bitrate, sampleRate, coefficient = bitrateV1[bitrateIndex], sampleV1[sampleIndex], 144
	case 2:
		bitrate, sampleRate, coefficient = bitrateV2[bitrateIndex], sampleV2[sampleIndex], 72
	default:
		bitrate, sampleRate, coefficient = bitrateV2[bitrateIndex], sampleV25[sampleIndex], 72
	}
	size := coefficient*bitrate*1000/sampleRate + padding
	if size < 24 || size > len(b) {
		return 0
	}
	return size
}
