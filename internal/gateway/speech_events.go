package gateway

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"

	"opencrabs2api/internal/protocol"
)

// A multiple of three leaves base64 padding only on the final delta.
const speechEventChunkSize = 24 << 10

func writeSpeechEvents(w http.ResponseWriter, audio []byte, usage *protocol.Usage) error {
	if len(audio) == 0 {
		return errors.New("speech synthesis returned no audio")
	}
	if usage == nil || usage.Input < 0 || usage.Output < 0 || usage.Total < usage.Input || usage.Total-usage.Input != usage.Output {
		return errors.New("speech events require complete upstream token counts")
	}
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	write := func(frame string) error {
		n, err := io.WriteString(w, frame)
		if err != nil {
			return err
		}
		if n != len(frame) {
			return io.ErrShortWrite
		}
		if err := controller.Flush(); !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		return nil
	}
	for len(audio) > 0 {
		n := min(len(audio), speechEventChunkSize)
		encoded := base64.StdEncoding.EncodeToString(audio[:n])
		if err := write("event: speech.audio.delta\ndata: {\"type\":\"speech.audio.delta\",\"audio\":\"" + encoded + "\"}\n\n"); err != nil {
			return err
		}
		audio = audio[n:]
	}
	return write(fmt.Sprintf("event: speech.audio.done\ndata: {\"type\":\"speech.audio.done\",\"usage\":{\"input_tokens\":%d,\"output_tokens\":%d,\"total_tokens\":%d}}\n\n", usage.Input, usage.Output, usage.Total))
}
