package speechaudio

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func tone(rate, seconds int) []byte {
	data := make([]byte, rate*seconds*2)
	for n := 0; n < rate*seconds; n++ {
		sample := int16(6000 * math.Sin(2*math.Pi*240*float64(n)/float64(rate)))
		binary.LittleEndian.PutUint16(data[2*n:], uint16(sample))
	}
	return data
}

func TestPCMAndWAVWithoutFFmpeg(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	pcm := tone(24000, 1)
	got, err := Encode(context.Background(), pcm, 24000, 24000, "pcm", 1)
	if err != nil || !bytes.Equal(got, pcm) {
		t.Fatalf("PCM changed: %v", err)
	}
	got, err = Encode(context.Background(), pcm, 24000, 24000, "wav", 1)
	if err != nil {
		t.Fatal(err)
	}
	checkWAV(t, got, 24000)
	if !bytes.Equal(got[44:], pcm) {
		t.Error("WAV sample content changed")
	}
	if _, err = Encode(context.Background(), pcm, 24000, 24000, "mp3", 1); err == nil || !strings.Contains(err.Error(), "ffmpeg") {
		t.Fatalf("expected a missing ffmpeg error; got %v", err)
	}
}

func TestNativePlaybackResampling(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, hz := range []float64{1000, 11000} {
		pcm := make([]byte, 24000*2)
		for i := range 24000 {
			s := int16(16000 * math.Sin(2*math.Pi*hz*float64(i)/24000))
			binary.LittleEndian.PutUint16(pcm[2*i:], uint16(s))
		}
		out, err := Encode(context.Background(), pcm, 24000, 16000, "pcm", 1)
		if len(out) != 32000 || err != nil {
			t.Fatalf("resampled bytes = %d; error = %v", len(out), err)
		}
		peak := 0
		for i := 100; i < 15900; i++ {
			v := int(int16(binary.LittleEndian.Uint16(out[2*i:])))
			peak = max(peak, v, -v)
		}
		if hz == 1000 && peak < 15500 || hz == 11000 && peak > 100 {
			t.Fatalf("tone %v Hz has peak %d", hz, peak)
		}
	}
}

func checkWAV(t *testing.T, b []byte, rate int) {
	t.Helper()
	if len(b) < 44 || string(b[:4]) != "RIFF" || string(b[8:16]) != "WAVEfmt " || string(b[36:40]) != "data" {
		t.Fatal("invalid PCM WAV header")
	}
	if int(binary.LittleEndian.Uint32(b[4:8])) != len(b)-8 ||
		int(binary.LittleEndian.Uint32(b[40:44])) != len(b)-44 ||
		int(binary.LittleEndian.Uint32(b[24:28])) != rate ||
		binary.LittleEndian.Uint16(b[20:22]) != 1 ||
		binary.LittleEndian.Uint16(b[22:24]) != 1 ||
		binary.LittleEndian.Uint16(b[34:36]) != 16 {
		t.Fatal("incorrect WAV sizes, rate or audio layout")
	}
}

func TestCompressedFormats(t *testing.T) {
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(name + " unavailable")
		}
	}
	pcm := tone(24000, 1)
	for _, tc := range []struct{ format, codec, magic string }{
		{"mp3", "mp3", "ID3"},
		{"opus", "opus", "OggS"},
		{"aac", "aac", "\xff"},
		{"flac", "flac", "fLaC"},
	} {
		t.Run(tc.format, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			audio, err := Encode(ctx, pcm, 24000, 24000, tc.format, 1)
			if err != nil || !bytes.HasPrefix(audio, []byte(tc.magic)) {
				t.Fatalf("unexpected header converting to %s: %v", tc.format, err)
			}
			probe := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "stream=codec_name,sample_rate,channels", "-of", "json", "pipe:0")
			hideEncoderWindow(probe)
			probe.Stdin = bytes.NewReader(audio)
			raw, err := probe.Output()
			if err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				Streams []struct {
					Codec    string `json:"codec_name"`
					Rate     string `json:"sample_rate"`
					Channels int    `json:"channels"`
				}
			}
			wantRate := "24000"
			if tc.format == "opus" {
				wantRate = "48000"
			}
			if err := json.Unmarshal(raw, &decoded); err != nil || len(decoded.Streams) != 1 {
				t.Fatalf("ffprobe streams %s, %v", raw, err)
			}
			s := decoded.Streams[0]
			if s.Codec != tc.codec || s.Rate != wantRate || s.Channels != 1 {
				t.Errorf("unexpected audio stream %+v", s)
			}
		})
	}
}

func TestSpeedAndResample(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable")
	}
	pcm := tone(24000, 2)
	for _, speed := range []float64{0.25, 1, 2, 4} {
		t.Run(strconv.FormatFloat(speed, 'f', -1, 64), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			got, err := Encode(ctx, pcm, 24000, 16000, "wav", speed)
			if err != nil {
				t.Fatal(err)
			}
			checkWAV(t, got, 16000)
			seconds := float64(len(got)-44) / (2 * 16000)
			if math.Abs(seconds-2/speed) > 0.16 {
				t.Fatalf("duration %.3fs, want %.3fs", seconds, 2/speed)
			}
		})
	}
}

func TestRejectsInvalidAudioAndStopsOnCancellation(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		format string
		speed  float64
		data   []byte
	}{
		{"pcm", 1, []byte{1}},
		{"pcm", 1, nil},
		{"other", 1, []byte{0, 0}},
		{"mp3", 0, []byte{0, 0}},
		{"aac", math.NaN(), []byte{0, 0}},
	} {
		if _, err := Encode(ctx, tc.data, 24000, 24000, tc.format, tc.speed); err == nil {
			t.Errorf("accepted invalid %s request", tc.format)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Encode(canceled, []byte{0, 0}, 24000, 24000, "mp3", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}
