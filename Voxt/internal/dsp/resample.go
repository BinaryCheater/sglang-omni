package dsp

import (
	"encoding/binary"
	"math"
)

// resampleZeros is the sinc's zero crossings on each side of a sample.
const resampleZeros = 16

// Resampler converts a stream of PCM16 mono from one rate to another with
// a Hann-windowed sinc that cuts off below the lower rate's half. Not
// safe for concurrent use.
type Resampler struct {
	up, down int         // out/in as a reduced fraction
	half     int         // input samples on each side of an output sample
	taps     [][]float64 // the filter for each of the up phases
	buf      []float64   // input from sample base on
	base     int
	total    int // input samples so far, the leading zeros apart
	next     int // the next output sample
	odd      []byte
}

// NewResampler converts from rate in to rate out, both in Hz.
func NewResampler(in, out int) *Resampler {
	g := gcd(in, out)
	r := &Resampler{up: out / g, down: in / g}
	if in == out {
		return r
	}
	cutoff := math.Min(1, float64(out)/float64(in)) * 0.95
	r.half = int(math.Ceil(resampleZeros / cutoff))
	r.taps = make([][]float64, r.up)
	for phase := range r.taps {
		frac := float64(phase) / float64(r.up)
		taps := make([]float64, 2*r.half)
		sum := 0.0
		for i := range taps {
			x := float64(i-r.half+1) - frac
			taps[i] = cutoff * sinc(cutoff*x) * (0.5 + 0.5*math.Cos(math.Pi*x/float64(r.half+1)))
			sum += taps[i]
		}
		for i := range taps {
			taps[i] /= sum
		}
		r.taps[phase] = taps
	}
	r.base = -r.half
	r.buf = make([]float64, r.half)
	return r
}

// Process returns the output that pcm completes.
func (r *Resampler) Process(pcm []byte) []byte {
	if len(r.odd) > 0 && len(pcm) > 0 {
		pcm = append(r.odd, pcm...)
		r.odd = nil
	}
	if len(pcm)%2 != 0 {
		r.odd = []byte{pcm[len(pcm)-1]}
		pcm = pcm[:len(pcm)-1]
	}
	if r.taps == nil {
		return pcm
	}
	for i := 0; i < len(pcm); i += 2 {
		r.buf = append(r.buf, float64(int16(binary.LittleEndian.Uint16(pcm[i:]))))
	}
	r.total += len(pcm) / 2
	return r.run(math.MaxInt)
}

// Flush returns the rest of the output, once the input has ended.
func (r *Resampler) Flush() []byte {
	if r.taps == nil {
		return nil
	}
	r.buf = append(r.buf, make([]float64, r.half+1)...)
	return r.run((r.total*r.up + r.down - 1) / r.down)
}

// run makes the output samples before limit whose input is all there.
func (r *Resampler) run(limit int) []byte {
	var out []byte
	for ; r.next < limit; r.next++ {
		pos := r.next * r.down
		from := pos/r.up - r.half + 1 - r.base
		if from+2*r.half > len(r.buf) {
			break
		}
		sum := 0.0
		for i, tap := range r.taps[pos%r.up] {
			sum += tap * r.buf[from+i]
		}
		v, _ := toInt16(sum)
		out = binary.LittleEndian.AppendUint16(out, uint16(v))
	}
	if keep := r.next*r.down/r.up - r.half + 1 - r.base; keep > 0 {
		keep = min(keep, len(r.buf))
		r.buf = append(r.buf[:0], r.buf[keep:]...)
		r.base += keep
	}
	return out
}

func sinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	return math.Sin(math.Pi*x) / (math.Pi * x)
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}
