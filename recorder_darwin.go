//go:build darwin

package main

/*
#cgo LDFLAGS: -framework AudioToolbox -framework CoreAudio -framework CoreFoundation
#include "vpio_darwin.h"
#include <stdlib.h>
*/
import "C"

import (
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/gen2brain/malgo"
)

// vpioIdleTimeout controls how long an initialized (stopped) VoiceProcessingIO
// AudioUnit stays warm between consecutive dictations. Keeping it warm drops
// push-to-talk start latency from ~350 ms to ~55 ms, while tearing it down
// after idle releases CoreAudio's aggregate device cleanly.
const vpioIdleTimeout = 60 * time.Second

// ── Mic enumeration ────────────────────────────────────────────────

type micDevice struct {
	ID   uintptr // index into the capture-device enumeration
	Name string
}

func listMics() []micDevice {
	var cNames **C.char
	count := int(C.stt_list_input_device_names(&cNames))
	if count > 0 && cNames != nil {
		defer C.stt_free_device_names(cNames, C.int(count))
		ptrs := unsafe.Slice(cNames, count)
		mics := make([]micDevice, 0, count)
		for i, p := range ptrs {
			mics = append(mics, micDevice{ID: uintptr(i), Name: C.GoString(p)})
		}
		slog.Info("[REC] listMics: enumeration complete", "total", len(mics))
		return mics
	}

	// Fallback to malgo enumeration if CoreAudio returned nothing.
	ctx, err := malgo.InitContext(nil, malgo.ContextConfig{}, nil)
	if err != nil {
		slog.Error("[REC] listMics: InitContext failed", "err", err)
		return nil
	}
	defer func() { _ = ctx.Uninit(); ctx.Free() }()

	infos, err := ctx.Devices(malgo.Capture)
	if err != nil {
		slog.Error("[REC] listMics: enumeration failed", "err", err)
		return nil
	}
	var mics []micDevice
	for i, info := range infos {
		mics = append(mics, micDevice{ID: uintptr(i), Name: info.Name()})
	}
	slog.Info("[REC] listMics: enumeration complete", "total", len(mics))
	return mics
}

// ── cgo handle registry for VoiceProcessingIO callbacks ────────────

var (
	vpioRegMu   sync.RWMutex
	vpioReg     = map[uintptr]*recorder{}
	vpioNextID  atomic.Uintptr
)

func registerVPIORecorder(r *recorder) uintptr {
	id := vpioNextID.Add(1)
	vpioRegMu.Lock()
	vpioReg[id] = r
	vpioRegMu.Unlock()
	return id
}

//export goVPIOAudioCallback
func goVPIOAudioCallback(handleID C.uintptr_t, samples *C.float, count C.int) {
	if samples == nil || count <= 0 {
		return
	}
	vpioRegMu.RLock()
	r := vpioReg[uintptr(handleID)]
	vpioRegMu.RUnlock()
	if r == nil {
		return
	}
	in := unsafe.Slice((*float32)(unsafe.Pointer(samples)), int(count))
	r.handleVPIOFloat32(in)
}

// ── Audio recorder (CoreAudio VoiceProcessingIO with malgo fallback) ──

type recorder struct {
	// CoreAudio VoiceProcessingIO state (primary path: AEC + NS + AGC)
	vpioHandleID uintptr
	vpio         *C.stt_vpio_t
	vpioInDev    C.AudioDeviceID
	vpioOutDev   C.AudioDeviceID
	vpioRate     float64
	vpioIdle     *time.Timer
	usingVPIO    bool
	resampler    *pcmResampler
	chunker      *pcmChunker
	cbMu         sync.Mutex // guards resampler/chunker/allData from audio thread

	// malgo fallback state (raw HAL capture when VPIO is disabled or unsupported)
	ctx    *malgo.AllocatedContext
	device *malgo.Device

	mu         sync.Mutex
	running    bool
	deviceName string

	allData    []byte
	byteCount  int
	chunkCount int
	onChunk    func([]byte)
	log        *slog.Logger
}

func newRecorder(log *slog.Logger) *recorder {
	r := &recorder{log: log}
	r.vpioHandleID = registerVPIORecorder(r)
	r.log.Info("[REC] newRecorder: created", "device", "system default")
	return r
}

func (r *recorder) setDeviceName(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log.Info("[REC] Device changed", "old", r.deviceName, "new", name)
	r.deviceName = name
	if !r.running {
		r.disposeVPIOLocked()
	}
}

func (r *recorder) voiceProcessingEnabled() bool {
	if appConfig != nil && appConfig.VoiceProcessing != nil {
		return *appConfig.VoiceProcessing
	}
	return true
}

func (r *recorder) emitChunk(data []byte) {
	if len(data) == 0 {
		return
	}
	r.byteCount += len(data)
	r.chunkCount++
	if r.chunkCount%10 == 0 {
		r.log.Info("[REC] onRecv: progress", "chunks", r.chunkCount, "totalBytes", r.byteCount)
	}
	if r.onChunk != nil {
		r.onChunk(data)
	} else {
		r.allData = append(r.allData, data...)
	}
}

func (r *recorder) handleVPIOFloat32(samples []float32) {
	r.cbMu.Lock()
	defer r.cbMu.Unlock()
	if r.resampler == nil || r.chunker == nil {
		return
	}
	pcm := r.resampler.push(samples)
	if len(pcm) > 0 {
		r.chunker.write(pcm, r.emitChunk)
	}
}

func (r *recorder) disposeVPIOLocked() {
	if r.vpioIdle != nil {
		r.vpioIdle.Stop()
		r.vpioIdle = nil
	}
	if r.vpio != nil {
		C.stt_vpio_close(r.vpio)
		r.vpio = nil
		r.vpioInDev = 0
		r.vpioOutDev = 0
		r.vpioRate = 0
	}
}

func (r *recorder) scheduleVPIOIdleDisposeLocked() {
	if r.vpioIdle != nil {
		r.vpioIdle.Stop()
	}
	r.vpioIdle = time.AfterFunc(vpioIdleTimeout, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.running {
			return
		}
		if r.vpio != nil {
			r.log.Info("[REC] VoiceProcessingIO idle timeout, releasing audio unit")
			r.disposeVPIOLocked()
		}
	})
}

func (r *recorder) startVPIOLocked() error {
	if r.vpioIdle != nil {
		r.vpioIdle.Stop()
		r.vpioIdle = nil
	}

	defIn := C.stt_default_input_device()
	defOut := C.stt_default_output_device()
	wantIn := defIn
	overrideIn := C.AudioDeviceID(0) // 0 == kAudioObjectUnknown (use system default directly)

	if r.deviceName != "" {
		cName := C.CString(r.deviceName)
		found := C.stt_find_input_device_by_name(cName)
		C.free(unsafe.Pointer(cName))
		if found != 0 {
			wantIn = found
			if found != defIn {
				overrideIn = found
			}
			r.log.Info("[REC] start: using selected mic", "name", r.deviceName)
		} else {
			r.log.Warn("[REC] start: selected microphone not found, using system default", "name", r.deviceName)
		}
	}

	// Rebuild the cached unit if either the input mic or the default output
	// speaker changed (e.g. AirPods connected/disconnected).
	if r.vpio != nil && (r.vpioInDev != wantIn || r.vpioOutDev != defOut) {
		r.log.Info("[REC] audio devices changed, rebuilding VoiceProcessingIO unit")
		r.disposeVPIOLocked()
	}

	if r.vpio == nil {
		var rate C.double
		var osErr C.OSStatus
		v := C.stt_vpio_open(overrideIn, defOut, C.uintptr_t(r.vpioHandleID), &rate, &osErr)
		if v == nil {
			return fmt.Errorf("VoiceProcessingIO open failed (OSStatus %d)", int(osErr))
		}
		r.vpio = v
		r.vpioInDev = wantIn
		r.vpioOutDev = defOut
		r.vpioRate = float64(rate)
	}

	r.cbMu.Lock()
	r.resampler = newPCMResampler(r.vpioRate)
	r.chunker = newPCMChunker(bufSize)
	r.cbMu.Unlock()

	if errCode := C.stt_vpio_start(r.vpio); errCode != 0 {
		// Cached handle may have gone stale after sleep/wake or device reset;
		// dispose and retry once with a fresh VoiceProcessingIO unit.
		r.disposeVPIOLocked()
		var rate C.double
		var osErr C.OSStatus
		v := C.stt_vpio_open(overrideIn, defOut, C.uintptr_t(r.vpioHandleID), &rate, &osErr)
		if v == nil {
			return fmt.Errorf("VoiceProcessingIO restart open failed (OSStatus %d)", int(osErr))
		}
		r.vpio = v
		r.vpioInDev = wantIn
		r.vpioOutDev = defOut
		r.vpioRate = float64(rate)
		r.cbMu.Lock()
		r.resampler = newPCMResampler(r.vpioRate)
		r.chunker = newPCMChunker(bufSize)
		r.cbMu.Unlock()
		if retryErr := C.stt_vpio_start(r.vpio); retryErr != 0 {
			r.disposeVPIOLocked()
			return fmt.Errorf("VoiceProcessingIO start failed (OSStatus %d)", int(retryErr))
		}
	}

	r.usingVPIO = true
	r.running = true
	r.log.Info("[REC] Recording started", "engine", "VoiceProcessingIO", "hwRate", int(r.vpioRate))
	return nil
}

func (r *recorder) startMalgoLocked() error {
	ctx, err := malgo.InitContext(nil, malgo.ContextConfig{}, nil)
	if err != nil {
		return fmt.Errorf("malgo InitContext: %w", err)
	}
	r.ctx = ctx

	cfg := malgo.DefaultDeviceConfig(malgo.Capture)
	cfg.Capture.Format = malgo.FormatS16
	cfg.Capture.Channels = audioCh
	cfg.SampleRate = sampleRate
	cfg.PeriodSizeInMilliseconds = bufDurationMs

	// Device enumeration order changes whenever Bluetooth devices connect or
	// disconnect. Resolve the saved name against the fresh enumeration for every
	// recording instead of retaining a stale numeric index.
	if r.deviceName != "" {
		infos, listErr := ctx.Devices(malgo.Capture)
		if listErr != nil {
			r.log.Warn("[REC] start: microphone enumeration failed, using system default", "name", r.deviceName, "err", listErr)
		} else {
			found := false
			for _, info := range infos {
				if info.Name() != r.deviceName {
					continue
				}
				id := info.ID
				cfg.Capture.DeviceID = id.Pointer()
				r.log.Info("[REC] start: using selected mic", "name", info.Name())
				found = true
				break
			}
			if !found {
				r.log.Warn("[REC] start: selected microphone not found, using system default", "name", r.deviceName)
			}
		}
	}

	onRecv := func(_, pcm []byte, _ uint32) {
		if len(pcm) == 0 {
			return
		}
		data := make([]byte, len(pcm))
		copy(data, pcm)
		r.cbMu.Lock()
		r.emitChunk(data)
		r.cbMu.Unlock()
	}

	device, err := malgo.InitDevice(ctx.Context, cfg, malgo.DeviceCallbacks{Data: onRecv})
	if err != nil {
		_ = ctx.Uninit()
		ctx.Free()
		r.ctx = nil
		return fmt.Errorf("malgo InitDevice: %w", err)
	}
	r.device = device

	if err := device.Start(); err != nil {
		device.Uninit()
		_ = ctx.Uninit()
		ctx.Free()
		r.device, r.ctx = nil, nil
		return fmt.Errorf("malgo device Start: %w", err)
	}

	r.usingVPIO = false
	r.running = true
	r.log.Info("[REC] Recording started", "engine", "malgo")
	return nil
}

func (r *recorder) start() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return nil
	}

	r.cbMu.Lock()
	r.allData = nil
	r.byteCount = 0
	r.chunkCount = 0
	r.cbMu.Unlock()

	if r.voiceProcessingEnabled() {
		if err := r.startVPIOLocked(); err == nil {
			return nil
		} else {
			r.log.Warn("[REC] VoiceProcessingIO unavailable, falling back to malgo", "err", err)
		}
	}
	return r.startMalgoLocked()
}

func (r *recorder) stop() (pcm []byte, total int) {
	// Drain: keep recording briefly after key release to capture
	// trailing speech still in the mic buffer.
	r.log.Info("[REC] stop: drain started")
	time.Sleep(200 * time.Millisecond)

	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.running {
		return r.allData, r.byteCount
	}
	r.running = false

	if r.usingVPIO {
		if r.vpio != nil {
			C.stt_vpio_stop(r.vpio)
			r.scheduleVPIOIdleDisposeLocked()
		}
		r.cbMu.Lock()
		if r.resampler != nil && r.chunker != nil {
			if tail := r.resampler.flush(); len(tail) > 0 {
				r.chunker.write(tail, r.emitChunk)
			}
			r.chunker.flush(r.emitChunk)
		}
		r.resampler = nil
		r.chunker = nil
		r.cbMu.Unlock()
		r.usingVPIO = false
	} else {
		if r.device != nil {
			r.device.Uninit() // stops the device and the callback stream
			r.device = nil
		}
		if r.ctx != nil {
			_ = r.ctx.Uninit()
			r.ctx.Free()
			r.ctx = nil
		}
	}

	r.log.Info("[REC] Recording stopped", "bytes", r.byteCount, "chunks", r.chunkCount,
		"duration", fmt.Sprintf("%.1fs", float64(r.byteCount)/float64(avgBytesPerSec)))
	return r.allData, r.byteCount
}
