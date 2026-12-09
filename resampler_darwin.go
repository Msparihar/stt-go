package main

import (
	"encoding/binary"
	"math"
)

// pcmResampler downsamples mono Float32 PCM at any hardware sample rate >= 16 kHz
// to 16 kHz mono Int16 little-endian PCM using a 63-tap Hamming-windowed sinc
// low-pass FIR filter (7.2 kHz cutoff) so high-frequency background audio does
// not alias into the speech band.
type pcmResampler struct {
	coeffs   []float64
	history  []float32
	pos      int
	phase    float64
	ratio    float64
	passthrough bool
}

func newPCMResampler(inputSampleRate float64) *pcmResampler {
	if inputSampleRate <= float64(sampleRate) {
		return &pcmResampler{
			ratio:       1,
			passthrough: true,
		}
	}
	const taps = 63
	coeffs := make([]float64, taps)
	middle := float64(taps-1) / 2.0
	cutoff := 7200.0 / inputSampleRate
	var sum float64
	for i := range taps {
		x := float64(i) - middle
		var sinc float64
		if x == 0 {
			sinc = 2.0 * cutoff
		} else {
			sinc = math.Sin(2.0*math.Pi*cutoff*x) / (math.Pi * x)
		}
		window := 0.54 - 0.46*math.Cos(2.0*math.Pi*float64(i)/float64(taps-1))
		coeffs[i] = sinc * window
		sum += coeffs[i]
	}
	for i := range coeffs {
		coeffs[i] /= sum
	}
	return &pcmResampler{
		coeffs:  coeffs,
		history: make([]float32, taps),
		ratio:   inputSampleRate / float64(sampleRate),
	}
}

func float32ToInt16(s float64) int16 {
	if math.IsNaN(s) || math.IsInf(s, 0) {
		return 0
	}
	if s > 1.0 {
		s = 1.0
	} else if s < -1.0 {
		s = -1.0
	}
	return int16(math.Round(s * 32767.0))
}

// push converts a block of mono Float32 samples into 16 kHz Int16 LE PCM bytes,
// preserving filter state and fractional sample phase across blocks.
func (r *pcmResampler) push(samples []float32) []byte {
	if len(samples) == 0 {
		return nil
	}
	if r.passthrough {
		out := make([]byte, len(samples)*2)
		for i, s := range samples {
			binary.LittleEndian.PutUint16(out[i*2:], uint16(float32ToInt16(float64(s))))
		}
		return out
	}

	estSamples := int(float64(len(samples))/r.ratio) + 2
	out := make([]byte, 0, estSamples*2)
	n := len(r.history)
	for _, s := range samples {
		r.history[r.pos] = s
		r.phase += 1.0
		if r.phase >= r.ratio {
			r.phase -= r.ratio
			var acc float64
			for tap, c := range r.coeffs {
				idx := r.pos - tap
				if idx < 0 {
					idx += n
				}
				acc += float64(r.history[idx]) * c
			}
			v := uint16(float32ToInt16(acc))
			out = append(out, byte(v), byte(v>>8))
		}
		r.pos++
		if r.pos == n {
			r.pos = 0
		}
	}
	return out
}

// flush drains the FIR filter tail at the end of a recording.
func (r *pcmResampler) flush() []byte {
	if r.passthrough || len(r.history) <= 1 {
		return nil
	}
	return r.push(make([]float32, len(r.history)-1))
}

// pcmChunker accumulates variable-sized PCM slices into fixed-size chunks
// (matching bufSize = 100 ms) for consistent streaming delivery.
type pcmChunker struct {
	chunkSize int
	buf       []byte
}

func newPCMChunker(chunkSize int) *pcmChunker {
	return &pcmChunker{
		chunkSize: chunkSize,
		buf:       make([]byte, 0, chunkSize*2),
	}
}

func (c *pcmChunker) write(data []byte, emit func([]byte)) {
	if len(data) == 0 {
		return
	}
	c.buf = append(c.buf, data...)
	for len(c.buf) >= c.chunkSize {
		chunk := make([]byte, c.chunkSize)
		copy(chunk, c.buf[:c.chunkSize])
		copy(c.buf, c.buf[c.chunkSize:])
		c.buf = c.buf[:len(c.buf)-c.chunkSize]
		emit(chunk)
	}
}

func (c *pcmChunker) flush(emit func([]byte)) {
	if len(c.buf) == 0 {
		return
	}
	chunk := make([]byte, len(c.buf))
	copy(chunk, c.buf)
	c.buf = c.buf[:0]
	emit(chunk)
}
