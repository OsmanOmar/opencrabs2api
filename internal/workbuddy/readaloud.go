package workbuddy

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"

	"opencrabs2api/internal/speechretry"
)

// StreamPCMDocument submits a finalized response in one synthesis request so
// the speaker can carry cadence and context across paragraph boundaries.
func (c *Client) StreamPCMDocument(ctx context.Context, text string, rate int, emit func([]byte) error) error {
	text, err := c.prepareText(text, true)
	if errors.Is(err, ErrNoSpeech) {
		return nil
	}
	if err != nil {
		return err
	}
	if rate <= 0 {
		rate = c.cfg.SampleRate
	}
	token, uid, err := c.credentials()
	if err != nil {
		return err
	}
	emitted := false
	err = c.streamPCMChunk(ctx, text, token, uid, rate, func(data []byte) error {
		emitted = true
		return emit(data)
	})
	var upstream *Error
	if emitted || !errors.As(err, &upstream) || upstream.Status != http.StatusRequestEntityTooLarge {
		return err
	}
	chunks := Split(text, c.cfg.ChunkRunes)
	if len(chunks) < 2 {
		return err
	}
	return c.streamPCMChunks(ctx, chunks, token, uid, rate, emit)
}

// Start playback with a short phrase. The rest still uses normal-sized chunks
// so a long answer does not generate a request for every sentence.
func readAloudLead(text string, limit int) (string, string) {
	if utf8.RuneCountInString(text) <= limit {
		return text, ""
	}
	cut, boundary := 0, 0
	for pos, r := range text {
		cut = pos + utf8.RuneLen(r)
		if strings.ContainsRune("。！？!?；;\n", r) {
			return text[:cut], text[cut:]
		}
		if strings.ContainsRune("，,、：: \t", r) {
			boundary = cut
		}
		limit--
		if limit == 0 {
			break
		}
	}
	if boundary > 0 {
		cut = boundary
	}
	return text[:cut], text[cut:]
}

// ReadAloudChunks shortens the first phrase while retaining normal chunk sizes
// for the remaining text. Callers supply speech-ready text.
func ReadAloudChunks(text string, limit int, first bool) []string {
	if !first {
		return Split(text, limit)
	}
	lead, rest := readAloudLead(text, min(64, limit))
	return append(Split(lead, limit), Split(rest, limit)...)
}

// Each upstream delta is split before queueing. Slow playback backpressures the
// producer after 512 KiB, irrespective of the number or size of its SSE events.
const pcmFrameBytes = 32 << 10

type pcmChunk struct {
	frames chan []byte
	err    error // Written before closing frames; read after the channel is drained.
}

func (p *pcmChunk) enqueue(ctx context.Context, pcm []byte) error {
	for len(pcm) > 0 {
		n := min(len(pcm), pcmFrameBytes)
		// A small slice of a large SSE delta must not pin the whole allocation.
		frame := bytes.Clone(pcm[:n])
		select {
		case p.frames <- frame:
		case <-ctx.Done():
			return ctx.Err()
		}
		pcm = pcm[n:]
	}
	return nil
}

func (c *Client) streamPCMChunks(ctx context.Context, chunks []string, token, uid string, rate int, emit func([]byte) error) error {
	if c.cfg.MaxConcurrent < 2 || len(chunks) < 2 {
		for _, chunk := range chunks {
			if err := c.streamPCMChunk(ctx, chunk, token, uid, rate, emit); err != nil {
				return err
			}
		}
		return nil
	}

	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() {
		cancel()
		workers.Wait()
	}()
	start := func(text string) *pcmChunk {
		p := &pcmChunk{frames: make(chan []byte, 16)}
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer close(p.frames)
			p.err = c.streamPCMChunk(ctx, text, token, uid, rate, func(data []byte) error { return p.enqueue(ctx, data) })
		}()
		return p
	}

	current := start(chunks[0])
	for i := range chunks {
		var next *pcmChunk
		for frame := range current.frames {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := emit(frame); err != nil {
				return err
			}
			if next == nil && i+1 < len(chunks) {
				next = start(chunks[i+1])
			}
		}
		if current.err != nil {
			return current.err
		}
		current = next
	}
	return nil
}

func (c *Client) streamPCMChunk(ctx context.Context, text, token, uid string, rate int, emit func([]byte) error) error {
	var playbackErr error
	_, err := speechretry.Do(ctx, func(ctx context.Context) ([]byte, error) {
		committed := false
		_, err := c.speak(ctx, token, uid, text, "pcm", rate, func(pcm []byte) error {
			// A failed write may already have delivered part of this delta.
			committed = true
			return emit(pcm)
		})
		if err != nil && committed {
			playbackErr = err
			return nil, nil
		}
		return nil, err
	})
	if playbackErr != nil {
		return playbackErr
	}
	return err
}
