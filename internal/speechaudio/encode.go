// Package speechaudio converts mono signed little-endian 16-bit PCM to speech API formats.
package speechaudio

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// A 24 kHz mono stream reaches this size after about 93 minutes.
const maxAudioBytes = 256 << 20

var (
	errAudioLimit = errors.New("audio exceeds the 256 MiB conversion limit")
	encoderSlots  = make(chan struct{}, 2)
)

// Encode encodes mono s16le PCM. PCM and WAV at the input rate and normal
// speed do not require FFmpeg. An empty format selects the API default, MP3.
func Encode(ctx context.Context, pcm []byte, inputRate, outputRate int, format string, speed float64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(pcm) == 0 || len(pcm)%2 != 0 {
		return nil, errors.New("expected a non-empty sequence of complete 16-bit PCM samples")
	}
	if len(pcm) > maxAudioBytes {
		return nil, errAudioLimit
	}
	if inputRate < 8000 || inputRate > 192000 || outputRate < 8000 || outputRate > 192000 {
		return nil, errors.New("audio sample rates must be between 8000 and 192000 Hz")
	}
	if !(speed >= 0.25 && speed <= 4) {
		return nil, errors.New("speech speed must be between 0.25 and 4")
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" {
		format = "mp3"
	}
	var codec, muxer string
	switch format {
	case "pcm", "wav":
		if speed == 1 && (inputRate == outputRate || inputRate == 24000 && outputRate == 16000) {
			if inputRate != outputRate {
				var err error
				pcm, err = pcm24To16(ctx, pcm)
				if err != nil {
					return nil, err
				}
			}
			if format == "wav" {
				return wave(pcm, outputRate), nil
			}
			return pcm, nil
		}
		// FFmpeg cannot seek on stdout to backfill a WAV length. Capture raw
		// samples and write the header once the actual length is known.
		codec, muxer = "pcm_s16le", "s16le"
	case "mp3":
		codec, muxer = "libmp3lame", "mp3"
	case "opus":
		codec, muxer = "libopus", "ogg"
		switch outputRate {
		case 8000, 12000, 16000, 24000, 48000:
		default:
			// Decoders play Ogg Opus on its standard 48 kHz timebase.
			outputRate = 48000
		}
	case "aac":
		codec, muxer = "aac", "adts"
	case "flac":
		codec, muxer = "flac", "flac"
	default:
		return nil, fmt.Errorf("unsupported speech response format %q", format)
	}

	select {
	case encoderSlots <- struct{}{}:
		defer func() { <-encoderSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	args := []string{
		"-hide_banner", "-loglevel", "error", "-nostdin", "-filter_threads", "1",
		"-f", "s16le", "-ar", strconv.Itoa(inputRate), "-ac", "1", "-i", "pipe:0",
		"-map", "0:a:0", "-map_metadata", "-1",
	}
	if speed != 1 {
		args = append(args, "-af", tempoFilter(speed))
	}
	args = append(args, "-ar", strconv.Itoa(outputRate), "-ac", "1", "-c:a", codec, "-threads", "1", "-f", muxer, "pipe:1")
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	hideEncoderWindow(cmd)
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = bytes.NewReader(pcm)
	output := cappedBuffer{limit: maxAudioBytes}
	diagnostics := cappedBuffer{limit: 4096}
	cmd.Stdout, cmd.Stderr = &output, &diagnostics
	if err := cmd.Run(); err != nil {
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case output.overflow:
			return nil, errAudioLimit
		case errors.Is(err, exec.ErrNotFound):
			return nil, fmt.Errorf("ffmpeg is required for %s conversion: %w", format, err)
		}
		return nil, fmt.Errorf("ffmpeg %s conversion failed: %w (%s)", format, err, strings.TrimSpace(diagnostics.buf.String()))
	}
	if output.buf.Len() == 0 {
		return nil, errors.New("ffmpeg produced no audio")
	}
	if format == "wav" {
		return wave(output.buf.Bytes(), outputRate), nil
	}
	return output.buf.Bytes(), nil
}

// Keep individual atempo stages within 0.5..2 to avoid skipping samples.
func tempoFilter(speed float64) string {
	prefix := ""
	switch {
	case speed < 0.5:
		prefix, speed = "atempo=0.5,", speed*2
	case speed > 2:
		prefix, speed = "atempo=2,", speed/2
	}
	return prefix + "atempo=" + strconv.FormatFloat(speed, 'f', -1, 64)
}

type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	room := b.limit - b.buf.Len()
	if len(p) > room {
		b.overflow = true
		n, _ := b.buf.Write(p[:room])
		return n, io.ErrShortWrite
	}
	return b.buf.Write(p)
}

func wave(pcm []byte, rate int) []byte {
	out := make([]byte, 44+len(pcm))
	copy(out, "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(out)-8))
	copy(out[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1)
	binary.LittleEndian.PutUint16(out[22:24], 1)
	binary.LittleEndian.PutUint32(out[24:28], uint32(rate))
	binary.LittleEndian.PutUint32(out[28:32], uint32(2*rate))
	binary.LittleEndian.PutUint16(out[32:34], 2)
	binary.LittleEndian.PutUint16(out[34:36], 16)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], uint32(len(pcm)))
	copy(out[44:], pcm)
	return out
}
