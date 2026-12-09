package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"opencrabs2api/internal/gemini"
	"opencrabs2api/internal/protocol"
	"opencrabs2api/internal/speechaudio"
	"opencrabs2api/internal/speechretry"
	"opencrabs2api/internal/workbuddy"
)

const speechRate = 24000

type speechRequest struct {
	Model        string          `json:"model"`
	Input        string          `json:"input"`
	Voice        json.RawMessage `json:"voice"`
	Instructions string          `json:"instructions"`
	Format       string          `json:"response_format"`
	Speed        *float64        `json:"speed"`
	StreamFormat string          `json:"stream_format"`
}

type selectedSpeech struct {
	model, voice string
	google       bool
}

var speechTypes = map[string]string{"mp3": "audio/mpeg", "wav": "audio/wav", "pcm": "audio/pcm", "aac": "audio/aac", "opus": "audio/ogg", "flac": "audio/flac"}
var speechVoices = map[string]string{"alloy": "Kore", "ash": "Orus", "ballad": "Charon", "coral": "Aoede", "echo": "Puck", "fable": "Fenrir", "onyx": "Algenib", "nova": "Zephyr", "sage": "Iapetus", "shimmer": "Leda", "verse": "Enceladus", "marin": "Sulafat", "cedar": "Schedar"}

func (g *Gateway) readAloudModel() string {
	if g.cfg.TTS.ReadAloudModel != "" {
		return g.cfg.TTS.ReadAloudModel
	}
	return g.cfg.TTS.Model
}

func (g *Gateway) selectSpeech(model, voice string) (selectedSpeech, error) {
	if model == "tts-1" {
		model = g.readAloudModel()
	}
	if model == g.cfg.TTS.Model {
		if _, alias := speechVoices[strings.ToLower(voice)]; !alias && voice != "" && voice != "default" && voice != "female" && voice != g.cfg.TTS.Voice {
			return selectedSpeech{}, fmt.Errorf("unsupported voice for %s", model)
		}
		return selectedSpeech{model: model, voice: g.cfg.TTS.Voice}, nil
	}
	if !slices.Contains(gemini.Models(), model) {
		return selectedSpeech{}, fmt.Errorf("unknown speech model %q", model)
	}
	if g.googleSpeech == nil {
		return selectedSpeech{}, errors.New("Gemini TTS is not configured; set tts.gemini_key_file")
	}
	if voice == "" || voice == "default" {
		voice = g.cfg.TTS.GeminiVoice
	}
	if mapped, ok := speechVoices[strings.ToLower(voice)]; ok {
		voice = mapped
	}
	return selectedSpeech{model: model, voice: voice, google: true}, nil
}

func speechVoice(raw json.RawMessage) (string, error) {
	var voice string
	if json.Unmarshal(raw, &voice) == nil && strings.TrimSpace(voice) != "" {
		return strings.TrimSpace(voice), nil
	}
	var custom struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &custom) == nil && strings.HasPrefix(custom.ID, "voice_") && len(custom.ID) > 6 {
		return custom.ID, nil
	}
	return "", errors.New("voice must be a voice name or an object with a voice id")
}

func (g *Gateway) audioSpeech(w http.ResponseWriter, r *http.Request, id string) {
	started := time.Now()
	status, model, stream := http.StatusOK, "", false
	g.requests.Add(1)
	g.active.Add(1)
	defer g.finishRequest(r, id, started, &status, &model, &stream)
	fail := func(code int, message, kind string) {
		status = code
		protocol.WriteError(w, protocol.Chat, code, message, kind, id)
	}
	if g.tts == nil {
		fail(503, "TTS is disabled", "service_unavailable")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		fail(400, "cannot read speech request", "invalid_request_error")
		return
	}
	var in speechRequest
	if json.Unmarshal(raw, &in) != nil {
		fail(400, "invalid speech request JSON", "invalid_request_error")
		return
	}
	format := strings.ToLower(strings.TrimSpace(in.Format))
	if format == "" {
		format = "mp3"
	}
	if speechTypes[format] == "" {
		fail(400, "response_format must be mp3, opus, aac, flac, wav or pcm", "invalid_request_error")
		return
	}
	if in.StreamFormat != "" && in.StreamFormat != "audio" && in.StreamFormat != "sse" {
		fail(400, "stream_format must be audio or sse", "invalid_request_error")
		return
	}
	if strings.TrimSpace(in.Input) == "" || utf8.RuneCountInString(in.Input) > min(4096, g.cfg.TTS.MaxInputRunes) {
		fail(400, fmt.Sprintf("input must contain 1 to %d characters", min(4096, g.cfg.TTS.MaxInputRunes)), "invalid_request_error")
		return
	}
	if strings.TrimSpace(in.Model) == "" {
		fail(400, "model is required", "invalid_request_error")
		return
	}
	voice, err := speechVoice(in.Voice)
	if err != nil {
		fail(400, err.Error(), "invalid_request_error")
		return
	}
	target, err := g.selectSpeech(in.Model, voice)
	if err != nil {
		fail(400, err.Error(), "invalid_request_error")
		return
	}
	model = target.model
	speed := 1.0
	if in.Speed != nil {
		speed = *in.Speed
	}
	if speed < 0.25 || speed > 4 {
		fail(400, "speed must be between 0.25 and 4", "invalid_request_error")
		return
	}
	if !target.google && strings.TrimSpace(in.Instructions) != "" {
		fail(400, "instructions are unsupported by this model", "invalid_request_error")
		return
	}
	if !target.google && in.StreamFormat == "sse" {
		fail(400, "stream_format sse is unsupported by this model; use audio", "invalid_request_error")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	var audio []byte
	var usage *protocol.Usage
	chunks := 1
	if target.google {
		callCtx, stop := context.WithTimeout(ctx, time.Duration(g.cfg.TTS.TimeoutSeconds)*time.Second)
		audio, usage, err = g.googleSpeech.PCMWithUsage(callCtx, target.model, target.voice, in.Instructions, in.Input)
		stop()
		if err == nil && in.StreamFormat == "sse" && usage == nil {
			err = errors.New("Gemini did not provide token usage for speech events")
		}
		if err == nil {
			audio, err = speechaudio.Encode(ctx, audio, speechRate, speechRate, format, speed)
		}
	} else {
		direct := speed == 1 && (format == "mp3" || format == "wav" || format == "pcm")
		upstreamFormat := format
		if !direct {
			upstreamFormat = "pcm"
		}
		var result workbuddy.Result
		result, err = g.tts.SynthesizeWithSampleRate(ctx, in.Input, upstreamFormat, speechRate)
		audio, chunks = result.Audio, result.Chunks
		if err == nil && !direct {
			audio, err = speechaudio.Encode(ctx, audio, speechRate, speechRate, format, speed)
		}
	}
	if err != nil {
		if r.Context().Err() != nil {
			status = 499
			return
		}
		code := http.StatusBadGateway
		var upstream speechretry.HTTPError
		switch {
		case errors.As(err, &upstream):
			upstreamCode, hint := upstream.SpeechHTTPStatus()
			switch upstreamCode {
			case 400, 404, 429, 503, 504:
				code = upstreamCode
			}
			if hint != "" {
				w.Header().Set("Retry-After", hint)
			} else if code == 429 {
				w.Header().Set("Retry-After", "5")
			}
		case errors.Is(err, workbuddy.ErrAuth), errors.Is(err, gemini.ErrKeyUnavailable):
			code = 503
		case errors.Is(err, context.DeadlineExceeded):
			code = 504
		case errors.Is(err, workbuddy.ErrNoSpeech):
			code = 400
		}
		fail(code, err.Error(), "upstream_error")
		return
	}
	w.Header().Set("X-TTS-Model", model)
	w.Header().Set("X-TTS-Voice", target.voice)
	w.Header().Set("X-TTS-Chunks", strconv.Itoa(chunks))
	if format == "pcm" {
		w.Header().Set("X-Audio-Sample-Rate", strconv.Itoa(speechRate))
		w.Header().Set("X-Audio-Channels", "1")
	}
	if in.StreamFormat == "sse" {
		stream = true
		if writeSpeechEvents(w, audio, usage) != nil {
			status = 499
		}
		return
	}
	w.Header().Set("Content-Type", speechTypes[format])
	w.Header().Set("Content-Length", strconv.Itoa(len(audio)))
	if _, err = w.Write(audio); err != nil {
		status = 499
	}
}

func (g *Gateway) googlePCM(ctx context.Context, target selectedSpeech, instructions, text string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(g.cfg.TTS.TimeoutSeconds)*time.Second)
	defer cancel()
	return g.googleSpeech.PCM(ctx, target.model, target.voice, instructions, text)
}

func (g *Gateway) ttsStatus() map[string]any {
	if g.tts == nil {
		return map[string]any{"enabled": false}
	}
	return map[string]any{"enabled": true, "model": g.cfg.TTS.Model, "read_aloud_model": g.readAloudModel(), "voice": g.cfg.TTS.Voice, "sample_rate": g.cfg.TTS.SampleRate, "sanitize": g.cfg.TTS.Sanitize, "proxied": g.cfg.TTS.Proxy != "", "gemini_configured": g.googleSpeech != nil}
}
