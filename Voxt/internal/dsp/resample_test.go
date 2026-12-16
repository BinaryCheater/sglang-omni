package dsp

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

func pcmTone(rate int, hz float64, n int) []byte {
	var b []byte
	for i := range n {
		b = binary.LittleEndian.AppendUint16(b, uint16(int16(10000*math.Sin(2*math.Pi*hz*float64(i)/float64(rate)))))
	}
	return b
}

func TestResampler(t *testing.T) {
	for _, rate := range []int{8000, 16000, 24000, 44100, 48000} {
		in := pcmTone(rate, 1000, rate) // a second
		whole := NewResampler(rate, 16000)
		out := append(whole.Process(in), whole.Flush()...)
		if n := len(out) / 2; n != 16000 {
			t.Errorf("%d Hz: %d samples, want 16000", rate, n)
			continue
		}
		want := pcmTone(16000, 1000, 16000)
		for i := 200; i < 15800; i++ { // the ends ramp
			got, exp := int16(binary.LittleEndian.Uint16(out[2*i:])), int16(binary.LittleEndian.Uint16(want[2*i:]))
			if d := math.Abs(float64(got) - float64(exp)); d > 100 {
				t.Errorf("%d Hz: sample %d is %d, want %d", rate, i, got, exp)
				break
			}
		}
		// Odd pieces give the same samples as one.
		pieces := NewResampler(rate, 16000)
		var joined []byte
		for rest := in; len(rest) > 0; {
			n := min(333, len(rest))
			joined = append(joined, pieces.Process(rest[:n])...)
			rest = rest[n:]
		}
		if joined = append(joined, pieces.Flush()...); !bytes.Equal(joined, out) {
			t.Errorf("%d Hz: pieces differ from the whole", rate)
		}
	}
}

// TestResamplerAliasing: a tone above the new rate's half is gone, not
// folded into the speech.
func TestResamplerAliasing(t *testing.T) {
	r := NewResampler(48000, 16000)
	out := r.Process(pcmTone(48000, 11000, 48000))
	for i := 200; i < len(out)/2-200; i++ {
		if v := int16(binary.LittleEndian.Uint16(out[2*i:])); v > 60 || v < -60 {
			t.Fatalf("sample %d is %d", i, v)
		}
	}
}
