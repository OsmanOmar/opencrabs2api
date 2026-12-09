package speechaudio

import (
	"context"
	"encoding/binary"
	"math"
)

// Gemini supplies 24 kHz samples while the Claude Code player requests 16 kHz.
// The 3:2 ratio needs just two phases (integer and half-sample). Windowed sinc
// interpolation low-passes the input before decimation to prevent aliasing.
const filterRadius = 24

var decimationFilter = func() [2][2 * filterRadius]float64 {
	var phases [2][2 * filterRadius]float64
	const cutoff = 7200.0 / 24000
	for phase, taps := range phases {
		var sum float64
		for i := range taps {
			x := float64(i-filterRadius+1) - float64(phase)/2
			sinc := 2 * cutoff
			if x != 0 {
				sinc = math.Sin(2*math.Pi*cutoff*x) / (math.Pi * x)
			}
			angle := math.Pi * x / filterRadius
			window := 0.42 + 0.5*math.Cos(angle) + 0.08*math.Cos(2*angle)
			phases[phase][i] = sinc * window
			sum += phases[phase][i]
		}
		for i := range taps {
			phases[phase][i] /= sum
		}
	}
	return phases
}()

func pcm24To16(ctx context.Context, pcm []byte) ([]byte, error) {
	inputSamples := len(pcm) / 2
	outputSamples := (inputSamples*2 + 1) / 3
	out := make([]byte, outputSamples*2)
	for i := range outputSamples {
		if i%4096 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		start := i*3/2 - filterRadius + 1
		var sum float64
		for tap, weight := range decimationFilter[i%2] {
			index := min(max(start+tap, 0), inputSamples-1) * 2
			sample := int16(binary.LittleEndian.Uint16(pcm[index:]))
			sum += float64(sample) * weight
		}
		value := int16(min(max(math.Round(sum), -32768), 32767))
		binary.LittleEndian.PutUint16(out[2*i:], uint16(value))
	}
	return out, nil
}
