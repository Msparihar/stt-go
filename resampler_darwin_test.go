package main

import (
	"encoding/binary"
	"math"
	"testing"
)

func decodeInt16LE(b []byte) []int16 {
	out := make([]int16, len(b)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(b[i*2:]))
	}
	return out
}

func rmsInt16(samples []int16) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, s := range samples {
		f := float64(s) / 32767.0
		sum += f * f
	}
	return math.Sqrt(sum / float64(len(samples)))
}

func TestPCMResamplerPassthrough16k(t *testing.T) {
	r := newPCMResampler(16000)
	in := []float32{0, 0.5, -0.5, 1.5, -1.5, float32(math.NaN())}
	out := decodeInt16LE(r.push(in))
	if len(out) != len(in) {
		t.Fatalf("len = %d, want %d", len(out), len(in))
	}
	if out[0] != 0 || out[1] != 16384 || out[2] != -16384 || out[3] != 32767 || out[4] != -32767 || out[5] != 0 {
		t.Fatalf("unexpected passthrough output: %v", out)
	}
	if tail := r.flush(); len(tail) != 0 {
		t.Fatalf("expected empty flush on passthrough, got %d bytes", len(tail))
	}
}

func TestPCMResampler48kPassbandAndStopband(t *testing.T) {
	const inRate = 48000.0
	const n = 48000 // 1 second

	// 1 kHz voice-band tone should pass with ~unity gain.
	passIn := make([]float32, n)
	for i := range n {
		passIn[i] = float32(0.5 * math.Sin(2*math.Pi*1000*float64(i)/inRate))
	}
	rPass := newPCMResampler(inRate)
	var passBytes []byte
	for i := 0; i < n; i += 512 {
		end := min(i+512, n)
		passBytes = append(passBytes, rPass.push(passIn[i:end])...)
	}
	passSamples := decodeInt16LE(passBytes)
	if len(passSamples) != 16000 {
		t.Fatalf("48k->16k sample count = %d, want 16000", len(passSamples))
	}
	// Skip initial filter settle (~32 output samples)
	passRMS := rmsInt16(passSamples[64:])
	expectedRMS := 0.5 / math.Sqrt2
	if math.Abs(passRMS-expectedRMS) > 0.02 {
		t.Fatalf("1 kHz passband RMS = %.4f, want ~%.4f", passRMS, expectedRMS)
	}

	// 12 kHz above-Nyquist tone should be strongly attenuated (no aliasing).
	stopIn := make([]float32, n)
	for i := range n {
		stopIn[i] = float32(0.5 * math.Sin(2*math.Pi*12000*float64(i)/inRate))
	}
	rStop := newPCMResampler(inRate)
	stopSamples := decodeInt16LE(rStop.push(stopIn))
	stopRMS := rmsInt16(stopSamples[64:])
	attenDB := 20 * math.Log10(passRMS/(stopRMS+1e-12))
	if attenDB < 40 {
		t.Fatalf("12 kHz stopband attenuation = %.1f dB (rms=%.6f), want >= 40 dB", attenDB, stopRMS)
	}
}

func TestPCMResampler44100FractionalRate(t *testing.T) {
	const inRate = 44100.0
	const n = 44100 // 1 second
	in := make([]float32, n)
	for i := range n {
		in[i] = 0.25
	}
	r := newPCMResampler(inRate)
	var out []byte
	for i := 0; i < n; i += 441 {
		out = append(out, r.push(in[i:i+441])...)
	}
	samples := decodeInt16LE(out)
	if samplesLen := len(samples); samplesLen < 15998 || samplesLen > 16002 {
		t.Fatalf("44.1k->16k sample count = %d, want ~16000", samplesLen)
	}
	// Steady-state DC should be preserved (~0.25 * 32767 = 8192).
	mid := samples[len(samples)/2]
	if mid < 8100 || mid > 8280 {
		t.Fatalf("DC sample = %d, want ~8192", mid)
	}
}

func TestPCMChunker(t *testing.T) {
	c := newPCMChunker(3200)
	var chunks [][]byte
	emit := func(b []byte) { chunks = append(chunks, b) }

	c.write(make([]byte, 1500), emit)
	c.write(make([]byte, 2000), emit) // 3500 -> emits 3200, keeps 300
	c.write(make([]byte, 6400), emit) // 6700 -> emits 3200, 3200, keeps 300
	if len(chunks) != 3 {
		t.Fatalf("emitted %d chunks before flush, want 3", len(chunks))
	}
	for i, ch := range chunks {
		if len(ch) != 3200 {
			t.Fatalf("chunk %d len = %d, want 3200", i, len(ch))
		}
	}
	c.flush(emit)
	if len(chunks) != 4 || len(chunks[3]) != 300 {
		t.Fatalf("flushed chunks = %d (last len=%d), want 4 (last len=300)", len(chunks), len(chunks[len(chunks)-1]))
	}
}
