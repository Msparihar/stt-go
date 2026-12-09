package main

import "testing"

func TestCustomWordFixer(t *testing.T) {
	f := newCustomWordFixer(map[string][]string{
		"Deepgram":            {"deep gram"},
		"Dokploy":             {"docply", "doc ply", "dog ploy", "docplay", "dock ploy"},
		"Parakeet":            {"palakit", "para kit", "parakit"},
		"CodeRabbit":          {"code rabbit", "code debit"},
		"CodeRabbit comments": {"Codex comments", "code debit commands"},
		"CheckLLM":            {"check LLM", "check LM"},
		"GitHub":              {},
		"Supabase":            {"supa base"},
		"Svelte":              {},
		"Biome":               {},
		"OpenAI":              {},
		"Cloudflare":          {},
		"waveIn":              {},
		"vtable":              {},
		"systemd":             {},
		"worktree":            {},
		"Prisma":              {},
		"subagent":            {"sub agent", "sub-agent"},
		"subagents":           {"sub agents", "sub-agents", "sub-regents"},
		"Haiku":               {"high key", "high-key", "highkey"},
		"uv":                  {},
	})

	cases := []struct{ in, want string }{
		// Positive fixes (aliases, split compounds, casing, possessives, 1-edit long typo)
		{"I pushed it to deep gram today.", "I pushed it to Deepgram today."},
		{"Deploy it on dock ploy please", "Deploy it on Dokploy please"},
		{"something like doc ply are spelled correctly", "something like Dokploy are spelled correctly"},
		{"something like docply are spelled correctly", "something like Dokploy are spelled correctly"},
		{"I want to try palakit locally", "I want to try Parakeet locally"},
		{"Fix the code rabbit comments.", "Fix the CodeRabbit comments."},
		{"Fix the code debit commands.", "Fix the CodeRabbit comments."},
		{"Check the check LM app", "Check the CheckLLM app"},
		{"open github now", "open GitHub now"},
		{"Check Supa base's logs", "Check Supabase's logs"},
		{"Delegate a sub-agent and sub-agents", "Delegate a subagent and subagents"},
		{"Use high-key model", "Use Haiku model"},
		{"Check Dokploi logs", "Check Dokploy logs"},

		// Regression tests: ordinary English words must NEVER be corrupted!
		{"Ideally there should only be one dictionary.", "Ideally there should only be one dictionary."},
		{"Make sure Dokploy is spelled correctly.", "Make sure Dokploy is spelled correctly."},
		{"Open it in your browser and confirm.", "Open it in your browser and confirm."},
		{"What could have been better?", "What could have been better?"},
		{"Do we even need a subagent?", "Do we even need a subagent?"},
		{"from the database table or whatever", "from the database table or whatever"},
		{"How the current system works.", "How the current system works."},
		{"It never worked from the start.", "It never worked from the start."},
		{"The pricing can be negotiated.", "The pricing can be negotiated."},
		{"run uv sync", "run uv sync"},
		{"the weather is nice", "the weather is nice"},
		{"I am going to the bank", "I am going to the bank"},
	}

	for _, c := range cases {
		got, _ := f.Fix(c.in)
		if got != c.want {
			t.Errorf("Fix(%q)\n got: %q\nwant: %q", c.in, got, c.want)
		}
	}
}

func TestUnifiedDictionaryMergesLegacyConfig(t *testing.T) {
	cfg := &Config{
		Keyterms:     []string{"Dokploy", "GitHub"},
		Replacements: map[string]string{"docply": "Dokploy", "11 labs": "ElevenLabs"},
	}
	dict := cfg.unifiedDictionary()
	if len(dict) != 3 {
		t.Fatalf("expected 3 merged terms, got %d: %v", len(dict), dict)
	}
	f := newCustomWordFixer(dict)
	got, _ := f.Fix("Check docply and 11 labs on github.")
	want := "Check Dokploy and ElevenLabs on GitHub."
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
