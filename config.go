package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// Config holds all user-configurable settings for stt-go.
type Config struct {
	DefaultBackend     string              `json:"default_backend"` // "deepgram", "elevenlabs", "api", "whisper_local", "parakeet_local"
	Language           string              `json:"language"`
	MicDevice          string              `json:"mic_device,omitempty"`          // saved mic name, empty = system default
	Dictionary         map[string][]string `json:"dictionary,omitempty"`          // unified word dictionary: canonical term -> "sounds like" aliases
	Keyterms           []string            `json:"keyterms,omitempty"`            // legacy: merged into Dictionary on load
	GraniteKeyterms    []string            `json:"granite_keyterms,omitempty"`    // short list for Granite; long lists make it drop punctuation
	Replacements       map[string]string   `json:"replacements,omitempty"`        // legacy: merged into Dictionary on load
	StreamingMode  bool              `json:"streaming_mode"`
	RealtimeModel  string            `json:"realtime_model,omitempty"` // default "gpt-4o-mini-transcribe"
	GroqModel      string            `json:"groq_model,omitempty"`     // default "whisper-large-v3"
	GrokModel      string            `json:"grok_model,omitempty"`     // xAI; default "grok-voice-transcribe-2.0"
	LocalWhisperURL    string        `json:"local_whisper_url,omitempty"`    // default http://127.0.0.1:5111/transcribe
	LocalWhisperPython string        `json:"local_whisper_python,omitempty"` // default <exeDir>/sidecar/.venv/Scripts/pythonw.exe, then pythonw on PATH
	LocalWhisperScript string        `json:"local_whisper_script,omitempty"` // default <exeDir>/sidecar/server.py
	Hotkey             string        `json:"hotkey,omitempty"`               // macOS push-to-talk modifier: ctrl (default), option, cmd, shift, fn, or left_/right_ variants; ignored on Windows
	TapToggle          *bool         `json:"tap_toggle,omitempty"`           // macOS: bare tap of the hotkey toggles recording on/off (default true); hold-to-talk always works
	VoiceProcessing    *bool         `json:"voice_processing,omitempty"`     // macOS: CoreAudio VoiceProcessingIO AEC/noise suppression/AGC (default true)
	APIKeys        struct {
		Deepgram   string `json:"deepgram"`
		OpenAI     string `json:"openai"`
		ElevenLabs string `json:"elevenlabs"`
		Groq       string `json:"groq"`
		XAI        string `json:"xai,omitempty"`
	} `json:"api_keys"`
}

// configPath returns the path to config.json next to the exe.
func configPath() string {
	return filepath.Join(appDataDir(), "config.json")
}

// loadConfig loads config.json. If it doesn't exist, creates a default one and returns it.
func loadConfig(log *slog.Logger) *Config {
	path := configPath()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			log.Info("[CFG] config.json not found, creating default config", "path", path)
			cfg := defaultConfig()
			if saveErr := saveConfig(cfg); saveErr != nil {
				log.Warn("[CFG] Failed to save default config", "err", saveErr)
			}
			return cfg
		}
		log.Warn("[CFG] Failed to read config.json, using defaults", "err", err)
		return defaultConfig()
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		log.Warn("[CFG] Failed to parse config.json, using defaults", "err", err)
		return defaultConfig()
	}

	// Fill in missing fields with defaults
	def := defaultConfig()
	if cfg.DefaultBackend == "" {
		cfg.DefaultBackend = def.DefaultBackend
	}
	if cfg.Language == "" {
		cfg.Language = def.Language
	}
	if len(cfg.Dictionary) == 0 && len(cfg.Keyterms) == 0 && len(cfg.Replacements) == 0 {
		cfg.Dictionary = def.Dictionary
	}

	log.Info("[CFG] Config loaded", "path", path, "backend", cfg.DefaultBackend, "language", cfg.Language)
	return &cfg
}

// saveConfig writes config.json with indentation.
func saveConfig(cfg *Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(configPath(), data, 0644)
}

// defaultConfig returns a Config with generic developer defaults.
func defaultConfig() *Config {
	cfg := &Config{
		DefaultBackend: "deepgram",
		Language:       "en",
		Dictionary: map[string][]string{
			// AI / LLM
			"OpenAI":        {},
			"Claude":        {},
			"Claude Code":   {"cloud code"},
			"Anthropic":     {},
			"Anthropic API": {},
			"GPT-4":         {},
			"Whisper":       {},
			"Parakeet":      {"palakit", "para kit", "parakit", "para keet"},
			"Deepgram":      {"deep gram"},
			"ElevenLabs":    {"11 labs", "11labs", "eleven labs"},
			"Codex":         {},
			"Context7":      {},
			"Scribe":        {},
			"Haiku":         {"high key", "high-key", "highkey", "highq"},
			"Haiku model":   {},
			"Claude Haiku":  {},
			"MCP":           {},
			"subagent":      {"sub agent", "sub-agent"},
			"subagents":     {"sub agents", "sub-agents", "sub-regents"},
			"worktree":      {},
			"CheckLLM":      {"check LLM", "check LM"},
			// Infrastructure
			"GitHub":     {},
			"GitLab":     {},
			"WinSCP":     {},
			"WSL":        {},
			"Ubuntu":     {},
			"Docker":     {},
			"Kubernetes": {},
			"Traefik":    {},
			"Dokploy":    {"docply", "doc ply", "dog ploy", "docplay", "dock ploy"},
			"Cloudflare": {},
			"Vercel":     {"Varsal"},
			"Supabase":   {"supa base"},
			"PostgreSQL": {},
			"Redis":      {},
			"SQLite":     {},
			"MongoDB":    {},
			"Hostinger":  {},
			"PM2":        {},
			"nginx":      {},
			"systemd":    {},
			// Languages & frameworks
			"TypeScript":   {},
			"JavaScript":   {},
			"Golang":       {},
			"Next.js":      {"next js"},
			"Svelte":       {},
			"Zustand":      {},
			"React Query":  {},
			"Tailwind CSS": {},
			"Prisma":       {},
			"Drizzle":      {},
			"tRPC":         {},
			"GraphQL":      {},
			"WebSocket":    {},
			"gRPC":         {},
			"FastAPI":      {},
			"Express":      {},
			// Tools & package managers
			"bun":                 {},
			"pnpm":                {},
			"uv":                  {},
			"cargo":               {},
			"npm":                 {},
			"ESLint":              {},
			"Prettier":            {},
			"Biome":               {},
			"Figma":               {},
			"Linear":              {},
			"htop":                {},
			"tmux":                {},
			"neovim":              {},
			"Playwright":          {"pay rate", "play rate"},
			"CodeRabbit":          {"code rabbit", "code debit", "code drabbit"},
			"CodeRabbit comments": {"Codex comments", "code debit commands", "code drabbit comments"},
			// Config & misc
			"CLAUDE.md":      {},
			".env.local":     {},
			"tsconfig":       {},
			"go.mod":         {},
			"Direct2D":       {},
			"Direct3D":       {},
			"Win32":          {},
			"GDI":            {},
			"syscall":        {},
			"vtable":         {},
			"HWND":           {},
			"PowerShell":     {},
			"IPv4":           {},
			"IPv6":           {},
			"systray":        {},
			"energye":        {},
			"waveIn":         {},
			"zshrc":          {},
			"bashrc":         {},
			"stt-go":         {},
			"lumberjack":     {},
			"PRD":            {},
			"EPUB":           {},
			"preview URL":    {"PV URL", "P.V. URL"},
			"stringify":      {},
			"JSON.stringify": {},
		},
	}
	return cfg
}

// unifiedDictionary returns the single merged dictionary (Dictionary plus any
// legacy Keyterms / Replacements fields from older config files).
func (c *Config) unifiedDictionary() map[string][]string {
	merged := make(map[string][]string)
	addAlias := func(canonical, alias string) {
		canonical = strings.TrimSpace(canonical)
		if canonical == "" {
			return
		}
		if _, ok := merged[canonical]; !ok {
			merged[canonical] = []string{}
		}
		alias = strings.TrimSpace(alias)
		if alias == "" || strings.EqualFold(alias, canonical) {
			return
		}
		for _, existing := range merged[canonical] {
			if strings.EqualFold(existing, alias) {
				return
			}
		}
		merged[canonical] = append(merged[canonical], alias)
	}

	if c != nil {
		for term, aliases := range c.Dictionary {
			addAlias(term, "")
			for _, a := range aliases {
				addAlias(term, a)
			}
		}
		for _, term := range c.Keyterms {
			addAlias(term, "")
		}
		for from, to := range c.Replacements {
			addAlias(to, from)
		}
	}
	return merged
}

// dictionaryTerms returns the sorted canonical terms from unifiedDictionary.
func (c *Config) dictionaryTerms() []string {
	dict := c.unifiedDictionary()
	terms := make([]string, 0, len(dict))
	for term := range dict {
		terms = append(terms, term)
	}
	// Deterministic order for Whisper/Deepgram/Grok prompt construction.
	for i := 1; i < len(terms); i++ {
		for j := i; j > 0 && terms[j] < terms[j-1]; j-- {
			terms[j], terms[j-1] = terms[j-1], terms[j]
		}
	}
	return terms
}

// runSetup runs an interactive CLI setup wizard to configure stt-go.
func runSetup(log *slog.Logger) {
	reader := bufio.NewReader(os.Stdin)

	readLine := func(prompt string) string {
		fmt.Print(prompt)
		line, _ := reader.ReadString('\n')
		return strings.TrimSpace(line)
	}

	fmt.Println("===========================================")
	fmt.Println("  STT-Go Setup")
	fmt.Println("===========================================")
	fmt.Println()

	cfg := defaultConfig()

	// Ask backend
	fmt.Println("Available backends:")
	fmt.Println("  1. deepgram        — Deepgram Nova-3 (recommended, fast streaming)")
	fmt.Println("  2. elevenlabs       — ElevenLabs Scribe streaming (low latency, 50-char hint)")
	fmt.Println("  3. elevenlabs_batch — ElevenLabs Scribe REST batch (full keyterms, slower)")
	fmt.Println("  4. api              — OpenAI Whisper REST (offline-friendly, slower)")
	fmt.Println("  5. whisper_stream   — OpenAI gpt-4o-mini-transcribe with SSE streaming")
	fmt.Println("  6. whisper_realtime — OpenAI Realtime API via WebSocket")
	fmt.Println("  7. whisper_local    — Local faster-whisper on GPU (offline, free)")
	fmt.Println()
	backendInput := readLine("Default backend [deepgram]: ")
	switch backendInput {
	case "elevenlabs", "2":
		cfg.DefaultBackend = "elevenlabs"
	case "elevenlabs_batch", "elbatch", "batch", "3":
		cfg.DefaultBackend = "elevenlabs_batch"
	case "api", "whisper", "4":
		cfg.DefaultBackend = "api"
	case "whisper_stream", "stream", "5":
		cfg.DefaultBackend = "whisper_stream"
	case "whisper_realtime", "realtime", "rt", "6":
		cfg.DefaultBackend = "whisper_realtime"
	case "whisper_local", "local", "7":
		cfg.DefaultBackend = "whisper_local"
	default:
		cfg.DefaultBackend = "deepgram"
	}
	fmt.Printf("Using backend: %s\n\n", cfg.DefaultBackend)

	// Ask for API keys based on backend
	fmt.Println("Enter API keys (press Enter to skip):")
	fmt.Println("Keys are stored in config.json next to the exe.")
	fmt.Println()

	switch cfg.DefaultBackend {
	case "deepgram":
		key := readLine("Deepgram API key: ")
		if key != "" {
			cfg.APIKeys.Deepgram = key
		}
	case "elevenlabs", "elevenlabs_batch":
		key := readLine("ElevenLabs API key: ")
		if key != "" {
			cfg.APIKeys.ElevenLabs = key
		}
	}

	// Always ask for OpenAI — used for Whisper fallback
	openaiKey := readLine("OpenAI API key (used for Whisper fallback): ")
	if openaiKey != "" {
		cfg.APIKeys.OpenAI = openaiKey
	}

	// Save config
	if err := saveConfig(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: Failed to save config: %v\n", err)
		log.Error("Setup failed to save config", "err", err)
		return
	}

	fmt.Println()
	fmt.Println("===========================================")
	fmt.Printf("Config saved to: %s\n", configPath())
	fmt.Println()
	fmt.Println("Run stt-go.exe to start.")
	fmt.Println("===========================================")
	log.Info("Setup complete", "config", configPath(), "backend", cfg.DefaultBackend)
}
