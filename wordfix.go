package main

import (
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Unified dictionary corrector for STT-Go.
//
// A single dictionary maps each canonical term to optional "sounds like"
// aliases (e.g. "Dokploy": ["docply", "doc ply", "dog ploy"]).
//
// Matching is deliberately conservative so ordinary English words ("spelled",
// "be one", "open", "system", "could have") are never corrupted into tech
// terms:
//  1. Exact normalized match on any explicit alias (case-, hyphen-, and
//     spacing-insensitive, word-boundary safe, possessive-aware).
//  2. Exact normalized match on any canonical term (fixes casing, hyphens,
//     and split compounds like "deep gram" -> "Deepgram", "github" -> "GitHub").
//  3. Single-word 1-character typo fix for long unambiguous terms (len >= 7,
//     same starting letter, not a prefix/suffix/plural of the term).

var (
	wordFixer  *customWordFixer
	wordFixLog *slog.Logger

	wordFixTokenRe     = regexp.MustCompile(`[\p{L}\p{M}\p{N}](?:\S*[\p{L}\p{M}\p{N}])?`)
	wordFixTokenOK     = regexp.MustCompile(`^[\p{L}\p{M}\p{N}'’.·-]+$`)
	wordFixGapRe       = regexp.MustCompile(`^[\t\p{Zs}]+$`)
	wordFixPossessive  = regexp.MustCompile(`(?i)['’]s$`)
	wordFixInnerPossRe = regexp.MustCompile(`(?i)['’]s\s`)
	wordFixASCIIKey    = regexp.MustCompile(`^[a-z0-9]+$`)
	wordFixLetters     = regexp.MustCompile(`^[a-z]+$`)
)

type wordFixEntry struct {
	word      string // canonical replacement
	key       string // collapsed lowercase ASCII key
	wordCount int    // number of space-separated words in source pattern
	isAlias   bool
}

type customWordFixer struct {
	exact     map[string]wordFixEntry // collapsed key -> canonical entry
	fuzzy     []wordFixEntry          // single-word canonical terms eligible for 1-edit match
	maxTokens int
}

type wordFix struct{ from, to string }

type wordFixMatch struct {
	word   string
	suffix string
	exact  bool
}

func newCustomWordFixer(dict map[string][]string) *customWordFixer {
	f := &customWordFixer{
		exact:     make(map[string]wordFixEntry),
		maxTokens: 4,
	}

	// Deterministic iteration order so overlapping entries resolve consistently.
	terms := make([]string, 0, len(dict))
	for term := range dict {
		terms = append(terms, term)
	}
	sort.Strings(terms)

	addEntry := func(canonical, pattern string, isAlias bool) {
		pattern = strings.Join(strings.Fields(pattern), " ")
		if pattern == "" || len(pattern) > 60 {
			return
		}
		wc := len(strings.Fields(pattern))
		if wc > f.maxTokens {
			f.maxTokens = wc
		}
		keys := []string{wordFixMatchKey(pattern)}
		if strings.Contains(pattern, "&") {
			keys = append(keys, wordFixMatchKey(strings.ReplaceAll(pattern, "&", " and ")))
		}
		for _, k := range keys {
			if k == "" || !wordFixASCIIKey.MatchString(k) {
				continue
			}
			// Explicit aliases should not overwrite an identical canonical term
			// unless no entry exists yet; canonical terms always win on their own key.
			if existing, ok := f.exact[k]; ok {
				if !existing.isAlias && isAlias {
					continue
				}
			}
			entry := wordFixEntry{
				word:      canonical,
				key:       k,
				wordCount: wc,
				isAlias:   isAlias,
			}
			f.exact[k] = entry
			if !isAlias && wc == 1 && len(k) >= 7 && wordFixLetters.MatchString(k) {
				f.fuzzy = append(f.fuzzy, entry)
			}
		}
	}

	// Register canonical terms first, then explicit aliases.
	for _, term := range terms {
		canonical := strings.Join(strings.Fields(term), " ")
		if canonical == "" || len(canonical) > 60 {
			continue
		}
		addEntry(canonical, canonical, false)
	}
	for _, term := range terms {
		canonical := strings.Join(strings.Fields(term), " ")
		if canonical == "" || len(canonical) > 60 {
			continue
		}
		for _, alias := range dict[term] {
			addEntry(canonical, alias, true)
		}
	}

	return f
}

func wordFixMatchKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

func wordFixEditDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for i := range prev {
		prev[i] = i
	}
	for i := 0; i < len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i + 1
		for j := 0; j < len(b); j++ {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}
			cur[j+1] = min(cur[j]+1, prev[j+1]+1, prev[j]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

func wordFixPreserveCase(original, replacement string) string {
	var letters []rune
	for _, r := range original {
		if unicode.IsLetter(r) {
			letters = append(letters, r)
		}
	}
	if len(letters) == 0 {
		return replacement
	}
	allUpper := true
	for _, r := range letters {
		if unicode.ToUpper(r) != r {
			allUpper = false
			break
		}
	}
	if allUpper && len(letters) > 1 {
		return strings.ToUpper(replacement)
	}
	if unicode.IsUpper(letters[0]) {
		rs := []rune(replacement)
		if len(rs) > 0 && unicode.IsLower(rs[0]) {
			rs[0] = unicode.ToUpper(rs[0])
			return string(rs)
		}
	}
	return replacement
}

func (f *customWordFixer) matchPhrase(phrase string, tokenCount int) *wordFixMatch {
	key := wordFixMatchKey(phrase)
	if key == "" || len(key) > 60 {
		return nil
	}
	suffix := wordFixPossessive.FindString(phrase)
	stem := key
	if suffix != "" && len(key) > 1 {
		stem = key[:len(key)-1]
	}
	if !wordFixASCIIKey.MatchString(stem) {
		return nil
	}
	inner := len(wordFixInnerPossRe.FindAllString(phrase, -1))

	// 1. Exact match on full key (handles terms/aliases that include 's).
	if e, ok := f.exact[key]; ok {
		if inner == 0 || inner <= len(wordFixInnerPossRe.FindAllString(e.word, -1)) {
			return &wordFixMatch{word: e.word, exact: true}
		}
	}

	// 2. Exact match on possessive stem ("Dokploy's", "Supabase's").
	if suffix != "" {
		if e, ok := f.exact[stem]; ok && !wordFixPossessive.MatchString(e.word) {
			if inner == 0 || inner <= len(wordFixInnerPossRe.FindAllString(e.word, -1)) {
				return &wordFixMatch{word: e.word, suffix: suffix, exact: true}
			}
		}
	}

	// 3. Conservative single-token 1-edit typo fix (no Soundex, no prefix/suffix/plural).
	if tokenCount != 1 || inner > 0 {
		return nil
	}
	candidate := key
	keepSuffix := false
	if suffix != "" {
		candidate = stem
		keepSuffix = true
	}
	if len(candidate) < 7 || !wordFixLetters.MatchString(candidate) {
		return nil
	}
	var match *wordFixMatch
	for _, e := range f.fuzzy {
		if candidate[0] != e.key[0] {
			continue
		}
		// Never turn a word into a prefix/suffix variant (e.g. system -> systemd,
		// subagents -> subagent, hosting -> hostinger).
		if strings.HasPrefix(e.key, candidate) || strings.HasPrefix(candidate, e.key) ||
			strings.HasSuffix(e.key, candidate) || strings.HasSuffix(candidate, e.key) {
			continue
		}
		d := len(candidate) - len(e.key)
		if d < -1 || d > 1 {
			continue
		}
		if wordFixEditDistance(candidate, e.key) == 1 {
			// Ambiguous if multiple terms match at distance 1; bail out safely.
			if match != nil {
				return nil
			}
			s := ""
			if keepSuffix && !wordFixPossessive.MatchString(e.word) {
				s = suffix
			}
			match = &wordFixMatch{word: e.word, suffix: s}
		}
	}
	return match
}

// Fix rewrites dictionary terms and aliases in text and returns the changes made.
func (f *customWordFixer) Fix(text string) (string, []wordFix) {
	if f == nil || len(f.exact) == 0 {
		return text, nil
	}
	type token struct {
		value      string
		start, end int
	}
	var tokens []token
	for _, loc := range wordFixTokenRe.FindAllStringIndex(text, -1) {
		v := text[loc[0]:loc[1]]
		if wordFixTokenOK.MatchString(v) {
			tokens = append(tokens, token{v, loc[0], loc[1]})
		}
	}
	var out strings.Builder
	var fixes []wordFix
	cursor := 0
	for i := 0; i < len(tokens); {
		var best *wordFixMatch
		bestCount := 0
		maxSpan := min(f.maxTokens, len(tokens)-i)
		// Longest exact match wins first (e.g. "code debit commands" ->
		// "CodeRabbit comments" over "code debit" -> "CodeRabbit").
		for count := maxSpan; count >= 1; count-- {
			slice := tokens[i : i+count]
			joined := true
			for k := 0; k < len(slice)-1; k++ {
				if !wordFixGapRe.MatchString(text[slice[k].end:slice[k+1].start]) {
					joined = false
					break
				}
			}
			if !joined {
				continue
			}
			m := f.matchPhrase(text[slice[0].start:slice[count-1].end], count)
			if m != nil {
				best, bestCount = m, count
				break
			}
		}
		if best == nil {
			i++
			continue
		}
		first, last := tokens[i], tokens[i+bestCount-1]
		from := text[first.start:last.end]
		to := wordFixPreserveCase(first.value, best.word) + best.suffix
		out.WriteString(text[cursor:first.start])
		out.WriteString(to)
		if from != to {
			fixes = append(fixes, wordFix{from: from, to: to})
		}
		cursor = last.end
		i += bestCount
	}
	out.WriteString(text[cursor:])
	return out.String(), fixes
}

// applyWordFix runs the dictionary fixer and logs every rewrite it makes.
func applyWordFix(text string) string {
	fixed, fixes := wordFixer.Fix(text)
	if wordFixLog != nil {
		for _, fx := range fixes {
			wordFixLog.Info("[WORDFIX] keyterm rewritten", "from", fx.from, "to", fx.to)
		}
	}
	return fixed
}
