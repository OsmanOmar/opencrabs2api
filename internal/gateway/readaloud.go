package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"opencrabs2api/internal/speechaudio"
	"opencrabs2api/internal/speechretry"
	"opencrabs2api/internal/workbuddy"
)

// readAloudPath is the WebSocket endpoint the Claude Desktop read-aloud client
// connects to. The client appends its own query string (output_format, voice,
// tts_speed, client_platform, language, organization_uuid), so the route is
// matched on the bare path only.
const readAloudPath = "/api/ws/text_to_speech/text_stream"

const (
	// readAloudFlushRunes is how much pending text triggers a synthesis pass
	// while the client is still streaming text in.
	readAloudFlushRunes = 180
	// Desktop sends the full answer and then close_stream in adjacent messages.
	// Allow that pair to arrive before treating the input as a growing stream.
	readAloudFinalizeGrace = 120 * time.Millisecond
	// Bound each pass while new text is still arriving.
	readAloudMaxFlushRunes = 560
	// readAloudFrameBytes is the size of one binary WebSocket frame. It must
	// stay even so frames never split a 16-bit sample; the client appends
	// every frame to its playback queue verbatim.
	readAloudFrameBytes = 32 * 1024
	// readAloudWriteTimeout bounds one frame write to a client that stopped
	// reading.
	readAloudWriteTimeout = 20 * time.Second
	// readAloudCloseWait bounds waiting for the client's WebSocket close frame
	// after sending CloseNormalClosure so unread frames do not trigger TCP RST.
	readAloudCloseWait = 2 * time.Second
)

var readAloudUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: readAloudFrameBytes,
	CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true
		} // Native clients omit Origin.
		u, err := url.Parse(origin)
		if err != nil || u.User != nil {
			return false
		}
		if u.Scheme == "app" && u.Host == "localhost" {
			return true
		}
		return (u.Scheme == "http" || u.Scheme == "https") && u.Host == r.Host &&
			(u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())
	},
}

// readAloudClientMessage is the subset of the client->server protocol this
// endpoint acts on. Everything else (keep_alive, pause_playback,
// resume_playback, set_playback_speed) is drained immediately by the reader
// goroutine and ignored: the audio is synthesized ahead and playback control
// happens inside the client.
type readAloudClientMessage struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// readAloudInbox decouples socket frame reading from blocking synthesis so
// periodic keep_alive frames never pile up in the kernel receive buffer.
type readAloudInbox struct {
	mu     sync.Mutex
	msgs   []readAloudClientMessage
	closed bool
	notify chan struct{}
}

func newReadAloudInbox() *readAloudInbox {
	return &readAloudInbox{notify: make(chan struct{}, 1)}
}

func (q *readAloudInbox) push(msg readAloudClientMessage) {
	q.mu.Lock()
	q.msgs = append(q.msgs, msg)
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

func (q *readAloudInbox) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

func (q *readAloudInbox) next(flushDue <-chan time.Time) (readAloudClientMessage, bool) {
	for {
		q.mu.Lock()
		if len(q.msgs) > 0 {
			msg := q.msgs[0]
			if msg.Type != "close_stream" {
				select {
				case <-flushDue:
					q.mu.Unlock()
					return readAloudClientMessage{Type: "flush_pending"}, true
				default:
				}
			}
			q.msgs = q.msgs[1:]
			q.mu.Unlock()
			return msg, true
		}
		if q.closed {
			q.mu.Unlock()
			return readAloudClientMessage{}, false
		}
		q.mu.Unlock()
		select {
		case <-q.notify:
		case <-flushDue:
			return readAloudClientMessage{Type: "flush_pending"}, true
		}
	}
}

type readAloudCompleteFrame struct {
	Type        string `json:"type"`
	AudioSentMs int64  `json:"audio_sent_ms"`
}

// readAloud serves /api/ws/text_to_speech/text_stream. It must be registered
// before g.authenticate because the read-aloud client opens the socket with no
// headers at all (a browser WebSocket cannot carry the local API key).
func (g *Gateway) readAloud(w http.ResponseWriter, r *http.Request, id string) {
	status := http.StatusSwitchingProtocols
	model := g.readAloudModel()
	stream := true
	started := time.Now()
	g.active.Add(1)
	defer g.finishRequest(r, id, started, &status, &model, &stream)

	// Desktop uses a loopback socket without credentials. A gateway listening
	// on a LAN address still requires its normal API key for remote clients.
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !net.ParseIP(host).IsLoopback() {
		if _, ok := g.authenticate(r); !ok {
			status = http.StatusUnauthorized
			http.Error(w, "local API key required", status)
			return
		}
	}
	conn, err := readAloudUpgrader.Upgrade(w, r, nil)
	if err != nil {
		status = http.StatusBadRequest
		slog.Warn("readaloud upgrade failed", "id", id, "err", err)
		return
	}
	conn.SetReadLimit(1 << 20)
	// http.Server sets a read deadline from ReadTimeout before the handler
	// runs; hijacked connections keep it. Clear it and rely on the client's
	// keep_alive traffic plus per-write deadlines instead.
	_ = conn.UnderlyingConn().SetDeadline(time.Time{})

	ctx, cancel := context.WithCancel(r.Context())
	inbox := newReadAloudInbox()
	readDone := make(chan struct{})
	defer func() {
		cancel()
		_ = conn.Close()
		<-readDone
	}()

	go func() {
		defer close(readDone)
		defer inbox.close()
		defer cancel()
		for {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if kind != websocket.TextMessage {
				continue
			}
			var msg readAloudClientMessage
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch msg.Type {
			case "text_chunk", "close_stream":
				inbox.push(msg)
			}
		}
	}()

	if g.tts == nil {
		status = http.StatusServiceUnavailable
		g.readAloudError(conn, "TTS is disabled; set tts.enabled in config.json")
		drainReadAloudClose(conn, readDone)
		return
	}

	query := r.URL.Query()
	sampleRate := parseReadAloudSampleRate(query.Get("output_format"), g.cfg.TTS.SampleRate)
	shortLead := query.Get("latency") == "interactive"

	var pending strings.Builder
	var sentBytes int64
	var flushDue <-chan time.Time
	completed := false
	for !completed {
		msg, ok := inbox.next(flushDue)
		if !ok {
			// Client went away. Nothing left to do; do not report an error
			// frame to a closed socket.
			return
		}
		switch msg.Type {
		case "text_chunk":
			pending.WriteString(msg.Text)
			if flushDue == nil && utf8.RuneCountInString(pending.String()) >= readAloudFlushRunes {
				flushDue = time.After(readAloudFinalizeGrace)
			}
			continue
		case "flush_pending":
			flushDue = nil
		case "close_stream":
			completed = true
		}
		if err := g.flushReadAloud(ctx, conn, &pending, completed, shortLead, sampleRate, &sentBytes); err != nil {
			if ctx.Err() != nil {
				return
			}
			status = http.StatusBadGateway
			g.readAloudError(conn, err.Error())
			drainReadAloudClose(conn, readDone)
			return
		}
	}

	var audioSentMs int64
	if sampleRate > 0 {
		audioSentMs = sentBytes * 1000 / int64(sampleRate*2)
	}
	payload, _ := json.Marshal(readAloudCompleteFrame{
		Type:        "SpeechComplete",
		AudioSentMs: audioSentMs,
	})
	_ = conn.SetWriteDeadline(time.Now().Add(readAloudWriteTimeout))
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		status = http.StatusBadGateway
		return
	}
	_ = conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
		time.Now().Add(readAloudWriteTimeout))
	drainReadAloudClose(conn, readDone)
}

func drainReadAloudClose(conn *websocket.Conn, readDone <-chan struct{}) {
	_ = conn.SetReadDeadline(time.Now().Add(readAloudCloseWait))
	<-readDone
}

// parseReadAloudSampleRate extracts the PCM sample rate from the client's
// output_format query parameter (e.g. "pcm_16000" or "pcm_24000") so both the
// main renderer (16 kHz) and artifact frames (24 kHz) receive matching audio.
func parseReadAloudSampleRate(outputFormat string, fallback int) int {
	raw, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(outputFormat)), "pcm_")
	if !ok {
		return fallback
	}
	rate, err := strconv.Atoi(raw)
	if err != nil || rate < 8000 || rate > 48000 {
		return fallback
	}
	return rate
}

// flushReadAloud synthesizes the speakable head of pending and streams it back
// as raw little-endian 16-bit mono PCM at the negotiated sample rate. When
// final is false the tail is kept for the next pass; when true everything left
// is spoken.
func (g *Gateway) flushReadAloud(ctx context.Context, conn *websocket.Conn, pending *strings.Builder, final, shortLead bool, sampleRate int, sentBytes *int64) error {
	maxRunes := g.cfg.TTS.MaxInputRunes
	if !final {
		maxRunes = min(maxRunes, readAloudMaxFlushRunes)
	}
	for {
		text := pending.String()
		if strings.TrimSpace(text) == "" {
			pending.Reset()
			return nil
		}
		head, tail := takeReadAloudChunk(text, final, maxRunes)
		if head == "" {
			// Not enough text to cut a sentence yet.
			return nil
		}
		chunk := strings.TrimSpace(head)
		pending.Reset()
		pending.WriteString(tail)
		if chunk == "" {
			continue
		}
		if err := g.speakReadAloud(ctx, conn, chunk, final && !shortLead, sampleRate, sentBytes); err != nil {
			return err
		}
		if !final || strings.TrimSpace(pending.String()) == "" {
			return nil
		}
	}
}

func (g *Gateway) speakReadAloud(ctx context.Context, conn *websocket.Conn, text string, wholeDocument bool, sampleRate int, sentBytes *int64) error {
	target, err := g.selectSpeech(g.readAloudModel(), "")
	if err != nil {
		return err
	}
	if target.google {
		if g.cfg.TTS.Sanitize {
			text = workbuddy.Sanitize(text)
		}
		for _, part := range workbuddy.ReadAloudChunks(text, g.cfg.TTS.ChunkRunes, *sentBytes == 0) {
			pcm, err := speechretry.Do(ctx, func(ctx context.Context) ([]byte, error) { return g.googlePCM(ctx, target, "", part) })
			if err != nil {
				return err
			}
			pcm, err = speechaudio.Encode(ctx, pcm, speechRate, sampleRate, "pcm", 1)
			if err != nil {
				return err
			}
			if err = writeReadAloudPCM(conn, pcm, sentBytes); err != nil {
				return err
			}
		}
		return nil
	}
	emit := func(pcm []byte) error {
		return writeReadAloudPCM(conn, pcm, sentBytes)
	}
	if wholeDocument {
		return g.tts.StreamPCMDocument(ctx, text, sampleRate, emit)
	}
	return g.tts.StreamPCM(ctx, text, sampleRate, *sentBytes == 0, emit)
}

func writeReadAloudPCM(conn *websocket.Conn, pcm []byte, sentBytes *int64) error {
	if len(pcm)%2 != 0 {
		pcm = pcm[:len(pcm)-1]
	}
	for len(pcm) > 0 {
		n := len(pcm)
		if n > readAloudFrameBytes {
			n = readAloudFrameBytes
		}
		_ = conn.SetWriteDeadline(time.Now().Add(readAloudWriteTimeout))
		if err := conn.WriteMessage(websocket.BinaryMessage, pcm[:n]); err != nil {
			return err
		}
		*sentBytes += int64(n)
		pcm = pcm[n:]
	}
	return nil
}

// readAloudError sends the terminal error frame the client understands and
// closes the socket.
func (g *Gateway) readAloudError(conn *websocket.Conn, message string) {
	payload, _ := json.Marshal(map[string]string{"type": "SpeechError", "message": message})
	_ = conn.SetWriteDeadline(time.Now().Add(readAloudWriteTimeout))
	_ = conn.WriteMessage(websocket.TextMessage, payload)
	_ = conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseInternalServerErr, ""),
		time.Now().Add(readAloudWriteTimeout))
}

// takeReadAloudChunk splits one speakable piece off the front of s. It prefers
// a sentence boundary and bounds each pass by maxRunes. Once the sender is done
// the provider can plan the remaining segments together up to its input limit.
func takeReadAloudChunk(s string, final bool, maxRunes int) (string, string) {
	const minRunes = readAloudFlushRunes
	count := 0
	boundary := -1
	for i, r := range s {
		count++
		if count >= minRunes {
			switch r {
			case '。', '！', '？', '!', '?', '；', ';', '…', '\n':
				boundary = i + utf8.RuneLen(r)
			case '.':
				next := i + 1
				if next >= len(s) || s[next] == ' ' || s[next] == '\n' {
					boundary = next
				}
			}
		}
		if count >= maxRunes {
			if final && i+utf8.RuneLen(r) == len(s) {
				return s, ""
			}
			if boundary > 0 {
				return s[:boundary], s[boundary:]
			}
			return s[:i+utf8.RuneLen(r)], s[i+utf8.RuneLen(r):]
		}
	}
	if final {
		return s, ""
	}
	if boundary > 0 {
		return s[:boundary], s[boundary:]
	}
	return "", s
}
