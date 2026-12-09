//go:build darwin

package main

import (
	"io"
	"log/slog"
	"testing"
	"time"
)

func TestDarwinRecorderVoiceProcessingIO(t *testing.T) {
	mics := listMics()
	if len(mics) == 0 {
		t.Skip("no CoreAudio input devices available")
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rec := newRecorder(logger)
	defer func() {
		rec.mu.Lock()
		rec.disposeVPIOLocked()
		rec.mu.Unlock()
	}()

	// First recording (cold VPIO init).
	if err := rec.start(); err != nil {
		t.Fatalf("first start failed: %v", err)
	}
	if !rec.usingVPIO {
		t.Fatalf("expected VoiceProcessingIO engine, fell back to malgo")
	}
	time.Sleep(350 * time.Millisecond)
	pcm1, total1 := rec.stop()
	if total1 == 0 || len(pcm1) != total1 || len(pcm1)%2 != 0 {
		t.Fatalf("unexpected first capture: len=%d total=%d", len(pcm1), total1)
	}

	// Second recording (warm cached VPIO unit).
	t0 := time.Now()
	if err := rec.start(); err != nil {
		t.Fatalf("second start failed: %v", err)
	}
	warmStart := time.Since(t0)
	if !rec.usingVPIO {
		t.Fatalf("expected VoiceProcessingIO engine on warm restart")
	}
	time.Sleep(250 * time.Millisecond)
	pcm2, total2 := rec.stop()
	if total2 == 0 || len(pcm2) != total2 || len(pcm2)%2 != 0 {
		t.Fatalf("unexpected second capture: len=%d total=%d", len(pcm2), total2)
	}
	t.Logf("VPIO ok: pass1=%dB pass2=%dB warmStart=%v hwRate=%.0fHz", total1, total2, warmStart.Round(time.Millisecond), rec.vpioRate)
}
