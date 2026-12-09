package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"opencrabs2api/internal/jsonutil"
	"opencrabs2api/internal/protocol"
)

const maxSSEFrame = 16 << 20

var errNativeUpstream = errors.New("upstream reported a streaming error")

type nativeFrame struct {
	data []byte
	err  error
}

// Read complete SSE frames, preserving their exact bytes. Memory is bounded
// even for a peer that never terminates a line. Only this goroutine reads;
// only the relay loop writes, so heartbeats cannot interleave with JSON.
func readNativeFrames(ctx context.Context, r io.Reader, out chan<- nativeFrame) {
	defer close(out)
	reader := bufio.NewReaderSize(r, 32<<10)
	var frame []byte
	lineStart := 0
	send := func(f nativeFrame) bool {
		select {
		case out <- f:
			return true
		case <-ctx.Done():
			return false
		}
	}
	for {
		part, err := reader.ReadSlice('\n')
		if len(frame)+len(part) > maxSSEFrame {
			send(nativeFrame{err: errors.New("SSE frame exceeds 16 MiB")})
			return
		}
		frame = append(frame, part...)
		if err == nil {
			line := frame[lineStart:]
			lineStart = len(frame)
			if bytes.Equal(line, []byte("\n")) || bytes.Equal(line, []byte("\r\n")) {
				if !send(nativeFrame{data: frame}) {
					return
				}
				frame = nil
				lineStart = 0
			}
		} else if err != bufio.ErrBufferFull {
			if err == io.EOF && len(frame) > 0 {
				err = io.ErrUnexpectedEOF
			}
			send(nativeFrame{err: err})
			return
		}
	}
}

type nativeStreamState struct {
	usage                    protocol.Usage
	started, delta, finished bool
	tools                    map[int]*nativeToolInput
	argumentBytes            int
}

func (s *nativeStreamState) observe(frame []byte, p protocol.Protocol) (bool, error) {
	var event string
	var data []string
	for _, line := range strings.Split(string(frame), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "event:") {
			event = strings.TrimSpace(line[6:])
		}
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(line[5:], " "))
		}
	}
	if len(data) == 0 {
		return false, nil
	}
	text := strings.Join(data, "\n")
	if text == "[DONE]" && p == protocol.Chat {
		if !s.finished {
			return false, errors.New("Chat stream ended without finish_reason")
		}
		return true, nil
	}
	var item map[string]any
	if json.Unmarshal([]byte(text), &item) != nil {
		return false, errors.New("invalid JSON in upstream SSE frame")
	}
	typ := jsonutil.StringAt(item, "type")
	if typ == "" {
		typ = event
	}
	if typ == "error" || item["error"] != nil || typ == "response.failed" || typ == "response.cancelled" {
		return true, errNativeUpstream
	}
	switch p {
	case protocol.Anthropic:
		if err := s.validateToolEvent(typ, item); err != nil {
			return false, err
		}
		switch typ {
		case "message_start":
			s.started = true
			s.updateUsage(p, jsonutil.MapAt(item, "message"))
		case "message_delta":
			s.delta = true
			s.updateUsage(p, item)
		case "message_stop":
			if !s.started || !s.delta {
				return false, errors.New("Messages stream is missing message_start or message_delta")
			}
			return true, nil
		}
	case protocol.Responses:
		if typ == "response.completed" || typ == "response.incomplete" {
			s.updateUsage(p, jsonutil.MapAt(item, "response"))
			return true, nil
		}
	case protocol.Chat:
		s.updateUsage(p, item)
		for _, raw := range jsonutil.SliceAt(item, "choices") {
			choice, _ := raw.(map[string]any)
			if stop := jsonutil.StringAt(choice, "finish_reason"); stop != "" {
				s.finished = true
				if stop == "error" || stop == "server_error" {
					return true, errNativeUpstream
				}
			}
		}
	}
	return false, nil
}
func (s *nativeStreamState) updateUsage(p protocol.Protocol, body map[string]any) {
	if len(jsonutil.MapAt(body, "usage")) == 0 {
		return
	}
	raw, _ := json.Marshal(body)
	usage, _ := protocol.ResponseUsage(p, raw)
	// Cumulative fields may be omitted in message_delta; never erase start usage.
	if usage.Input > s.usage.Input {
		s.usage.Input = usage.Input
	}
	if usage.Output > s.usage.Output {
		s.usage.Output = usage.Output
	}
}

func relayNativeStream(ctx context.Context, w http.ResponseWriter, body io.ReadCloser, p protocol.Protocol, heartbeat time.Duration) (protocol.Usage, error) {
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer body.Close()
	frames := make(chan nativeFrame, 1)
	go readNativeFrames(readCtx, body, frames)
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	state := nativeStreamState{}
	write := func(data []byte) error {
		// A stalled downstream must not keep this request and reader alive forever.
		deadline := time.Now().Add(30 * time.Second)
		if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
			deadline = end
		}
		_ = http.NewResponseController(w).SetWriteDeadline(deadline)
		_, err := w.Write(data)
		if err == nil {
			err = http.NewResponseController(w).Flush()
		}
		return err
	}
	defer http.NewResponseController(w).SetWriteDeadline(time.Time{})
	fail := func(err error) (protocol.Usage, error) {
		if ctx.Err() != nil {
			return state.usage, ctx.Err()
		}
		typ := "api_error"
		message := err.Error()
		payload := map[string]any{"type": "error", "error": map[string]any{"type": typ, "message": message}}
		data, _ := json.Marshal(payload)
		// An explicit error is safe across clients; never append message_stop,
		// [DONE], a tool block stop or response.completed after a truncated stream.
		_ = write([]byte(fmt.Sprintf("event: error\ndata: %s\n\n", data)))
		return state.usage, err
	}
	for {
		select {
		case <-ctx.Done():
			return state.usage, ctx.Err()
		case <-ticker.C:
			ping := []byte(": opencrabs2api keepalive\n\n")
			if p == protocol.Anthropic {
				ping = []byte("event: ping\ndata: {\"type\":\"ping\"}\n\n")
			}
			if err := write(ping); err != nil {
				return state.usage, err
			}
		case frame, ok := <-frames:
			if !ok {
				return fail(io.ErrUnexpectedEOF)
			}
			if frame.err != nil {
				if frame.err == io.EOF {
					frame.err = io.ErrUnexpectedEOF
				}
				return fail(frame.err)
			}
			done, err := state.observe(frame.data, p)
			if errors.Is(err, errNativeUpstream) {
				if writeErr := write(frame.data); writeErr != nil {
					return state.usage, writeErr
				}
				return state.usage, err
			}
			if err != nil {
				return fail(err)
			}
			if err := write(frame.data); err != nil {
				return state.usage, err
			}
			if done {
				return state.usage, nil
			}
		}
	}
}
