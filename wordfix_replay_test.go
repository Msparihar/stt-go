package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Replays logged transcripts through the keyterm fixer and prints every rewrite.
// Run: STT_REPLAY_DIR="$HOME/Library/Application Support/STT-Go" go test -run TestWordFixReplay -v .
func TestWordFixReplay(t *testing.T) {
	dir := os.Getenv("STT_REPLAY_DIR")
	if dir == "" {
		t.Skip("set STT_REPLAY_DIR to replay logged transcripts")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	f := newCustomWordFixer(cfg.unifiedDictionary())
	textRe := regexp.MustCompile(`text=("(?:[^"\\]|\\.)*")`)
	files, _ := filepath.Glob(filepath.Join(dir, "stt-go*.log*"))
	pairs := map[string]int{}
	examples := map[string]string{}
	total, changed := 0, 0
	for _, path := range files {
		fh, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var r io.Reader = fh
		if strings.HasSuffix(path, ".gz") {
			gz, err := gzip.NewReader(fh)
			if err != nil {
				t.Fatal(err)
			}
			r = gz
		}
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			if !strings.Contains(line, `msg="[STT] result"`) {
				continue
			}
			m := textRe.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			text, err := strconv.Unquote(m[1])
			if err != nil {
				continue
			}
			total++
			_, fixes := f.Fix(text)
			if len(fixes) > 0 {
				changed++
			}
			for _, fx := range fixes {
				k := fx.from + " -> " + fx.to
				pairs[k]++
				if _, ok := examples[k]; !ok {
					examples[k] = text
				}
			}
		}
		fh.Close()
	}
	keys := make([]string, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return pairs[keys[i]] > pairs[keys[j]] })
	fmt.Printf("transcripts=%d changed=%d distinct_rewrites=%d\n", total, changed, len(keys))
	for _, k := range keys {
		ex := examples[k]
		if len(ex) > 140 {
			ex = ex[:140] + "…"
		}
		fmt.Printf("%4d  %s   | %s\n", pairs[k], k, ex)
	}
}
