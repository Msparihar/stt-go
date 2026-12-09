package main

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// isHallucinationWall reports whether a transcript is a degenerate repetition
// loop — local Whisper on noisy or narrowband audio can emit hundreds of
// copies of one word ("pee pee pee..."). Such output must never be typed.
func isHallucinationWall(text string) bool {
	words := strings.Fields(text)
	if len(words) < 12 {
		return false
	}
	counts := make(map[string]int, len(words))
	best := 0
	for _, w := range words {
		k := strings.ToLower(strings.Trim(w, ".,!?"))
		counts[k]++
		if counts[k] > best {
			best = counts[k]
		}
	}
	return float64(best)/float64(len(words)) >= 0.6
}

// postProcess applies the unified dictionary (aliases, canonical casing, and
// safe typo fixes) to every transcription result before typing.
func postProcess(text string) string {
	return applyWordFix(text)
}

type sttService struct {
	backend    string
	lang       string
	apiKey     string
	openaiKey  string // cached at startup; avoids hot-path file reads
	groqKey    string // cached at startup; avoids hot-path file reads
	rec        *recorder
	dgc        *dgConn
	elc        *elConn
	log        *slog.Logger
	onState    func(trayState)
	overlay    *waveOverlay
	recT0      time.Time
	targetHwnd uintptr // foreground window when recording started

	// Real-time streaming state (non-nil only while a streaming session is active)
	rtSession   *rtSession
	rtTyper     *rtTyper
	rtMu        sync.Mutex
	rtFinalText string
	rtCtxCancel context.CancelFunc
}

func newSTTService(backend, lang string, log *slog.Logger) *sttService {
	s := &sttService{backend: backend, lang: lang, rec: newRecorder(log), log: log}

	// Cache keys that are needed across multiple backends or on every recording.
	s.openaiKey = readEnvKey("OPENAI_API_KEY")
	s.groqKey = readEnvKey("GROQ_API_KEY")

	switch backend {
	case "api":
		s.apiKey = s.openaiKey
		if s.apiKey == "" {
			log.Error("[SVC] OPENAI_API_KEY not found")
		}
		log.Info("[SVC] OpenAI client ready")
	case "whisper_stream":
		s.apiKey = s.openaiKey
		if s.apiKey == "" {
			log.Error("[SVC] OPENAI_API_KEY not found")
		}
		log.Info("[SVC] Whisper streaming client ready")
	case "whisper_realtime":
		s.apiKey = s.openaiKey
		if s.apiKey == "" {
			log.Error("[SVC] OPENAI_API_KEY not found")
		}
		log.Info("[SVC] Whisper Realtime client ready")
	case "whisper_live":
		s.apiKey = s.openaiKey
		if s.apiKey == "" {
			log.Error("[SVC] OPENAI_API_KEY not found")
		}
		log.Info("[SVC] Whisper Live client ready (streams during hold, types at release)")
	case "deepgram":
		s.apiKey = readEnvKey("DEEPGRAM_API_KEY")
		if s.apiKey == "" {
			log.Error("[SVC] DEEPGRAM_API_KEY not found")
		}
		s.dgc = newDGConn(s.apiKey, lang, log)
		log.Info("[SVC] Deepgram client ready (on-demand connection)")
	case "elevenlabs":
		s.apiKey = readEnvKey("ELEVENLABS_API_KEY")
		if s.apiKey == "" {
			log.Error("[SVC] ELEVENLABS_API_KEY not found")
		}
		s.elc = newELConn(s.apiKey, lang, log)
		log.Info("[SVC] ElevenLabs client ready (on-demand connection)")
	case "elevenlabs_batch":
		s.apiKey = readEnvKey("ELEVENLABS_API_KEY")
		if s.apiKey == "" {
			log.Error("[SVC] ELEVENLABS_API_KEY not found")
		}
		log.Info("[SVC] ElevenLabs batch client ready (REST upload with keyterms)")
	case "groq":
		s.apiKey = s.groqKey
		if s.apiKey == "" {
			log.Error("[SVC] GROQ_API_KEY not found")
		}
		log.Info("[SVC] Groq Whisper client ready")
	case "grok":
		s.apiKey = readEnvKey("XAI_API_KEY")
		if s.apiKey == "" {
			log.Error("[SVC] XAI_API_KEY not found")
		}
		log.Info("[SVC] xAI Grok client ready")
	case "whisper_local":
		ensureLocalWhisperSidecar("", log) // spawn sidecar if needed, then warm the model
		log.Info("[SVC] Local Whisper client ready (faster-whisper sidecar)")
	case "granite_local":
		ensureLocalWhisperSidecar("granite", log)
		log.Info("[SVC] Local Granite client ready (sidecar)")
	case "parakeet_local":
		ensureLocalWhisperSidecar("parakeet", log)
		log.Info("[SVC] Local Parakeet client ready (sidecar)")
	}
	log.Info("[SVC] STT Service initialized", "backend", backend, "language", lang)
	return s
}

func (s *sttService) switchBackend(backend string) {
	if backend == s.backend {
		return
	}
	s.log.Info("[SVC] Switching backend", "from", s.backend, "to", backend)

	// Close existing connections if switching away
	if s.backend == "deepgram" && s.dgc != nil {
		s.dgc.close()
		s.dgc = nil
	}
	if s.backend == "elevenlabs" && s.elc != nil {
		s.elc.close()
		s.elc = nil
	}
	// Free local-model VRAM when switching away from the sidecar. Switching
	// between Whisper and Granite needs no unload: the sidecar swaps them itself.
	if isLocalBackend(s.backend) && !isLocalBackend(backend) {
		unloadLocalWhisper(s.log)
	}

	s.backend = backend
	switch backend {
	case "api":
		s.apiKey = s.openaiKey
		if s.apiKey == "" {
			s.log.Error("[SVC] OPENAI_API_KEY not found")
		}
		s.log.Info("[SVC] Switched to Whisper")
	case "whisper_stream":
		s.apiKey = s.openaiKey
		if s.apiKey == "" {
			s.log.Error("[SVC] OPENAI_API_KEY not found")
		}
		s.log.Info("[SVC] Switched to Whisper Streaming")
	case "whisper_realtime":
		s.apiKey = s.openaiKey
		if s.apiKey == "" {
			s.log.Error("[SVC] OPENAI_API_KEY not found")
		}
		s.log.Info("[SVC] Switched to Whisper Realtime")
	case "whisper_live":
		s.apiKey = s.openaiKey
		if s.apiKey == "" {
			s.log.Error("[SVC] OPENAI_API_KEY not found")
		}
		s.log.Info("[SVC] Switched to Whisper Live (streams during hold, types at release)")
	case "deepgram":
		s.apiKey = readEnvKey("DEEPGRAM_API_KEY")
		if s.apiKey == "" {
			s.log.Error("[SVC] DEEPGRAM_API_KEY not found")
		}
		s.dgc = newDGConn(s.apiKey, s.lang, s.log)
		s.log.Info("[SVC] Switched to Deepgram (on-demand connection)")
	case "elevenlabs":
		s.apiKey = readEnvKey("ELEVENLABS_API_KEY")
		if s.apiKey == "" {
			s.log.Error("[SVC] ELEVENLABS_API_KEY not found")
		}
		s.elc = newELConn(s.apiKey, s.lang, s.log)
		s.log.Info("[SVC] Switched to ElevenLabs (on-demand connection)")
	case "elevenlabs_batch":
		s.apiKey = readEnvKey("ELEVENLABS_API_KEY")
		if s.apiKey == "" {
			s.log.Error("[SVC] ELEVENLABS_API_KEY not found")
		}
		s.log.Info("[SVC] Switched to ElevenLabs Batch (REST upload with keyterms)")
	case "groq":
		s.apiKey = s.groqKey
		if s.apiKey == "" {
			s.log.Error("[SVC] GROQ_API_KEY not found")
		}
		s.log.Info("[SVC] Switched to Groq Whisper")
	case "grok":
		s.apiKey = readEnvKey("XAI_API_KEY")
		if s.apiKey == "" {
			s.log.Error("[SVC] XAI_API_KEY not found")
		}
		s.log.Info("[SVC] Switched to xAI Grok")
	case "whisper_local":
		ensureLocalWhisperSidecar("", s.log) // spawn sidecar if needed, then warm the model
		s.log.Info("[SVC] Switched to Local Whisper (faster-whisper sidecar)")
	case "granite_local":
		ensureLocalWhisperSidecar("granite", s.log)
		s.log.Info("[SVC] Switched to Local Granite (sidecar)")
	case "parakeet_local":
		ensureLocalWhisperSidecar("parakeet", s.log)
		s.log.Info("[SVC] Switched to Local Parakeet (sidecar)")
	}
	if updateTrayTitle != nil {
		updateTrayTitle(backend)
	}
}

func (s *sttService) run(ctx context.Context) {
	s.log.Info("[SVC] STT Service running — hold " + hotkeyName + " to record, release to transcribe")

	pressed := false
	var releasedAt time.Time
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			s.log.Info("[SVC] STT Service stopped")
			return
		case <-tick.C:
			down := hotkeyDown()
			if down {
				if pressed && !releasedAt.IsZero() {
					s.log.Info("[KEY] spurious release absorbed", "gap", time.Since(releasedAt).Round(time.Millisecond))
				}
				releasedAt = time.Time{}
				if !pressed {
					pressed = true
					s.onPress()
				}
			} else if pressed {
				// releaseGrace: a release only counts if the key stays up.
				// Absorbs sub-grace drops (Logi Options+ flakes mid-hold).
				if releasedAt.IsZero() {
					releasedAt = time.Now()
				}
				if time.Since(releasedAt) >= releaseGrace {
					pressed = false
					releasedAt = time.Time{}
					s.onRelease()
				}
			}
		}
	}
}
