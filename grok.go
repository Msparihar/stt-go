package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
)

// xAI Grok batch speech-to-text. Docs:
// https://docs.x.ai/developers/model-capabilities/audio/speech-to-text
const grokTranscribeURL = "https://api.x.ai/v1/stt"

// xAI caps keyterms at 100 per request, 50 chars each.
const (
	grokMaxKeyterms   = 100
	grokMaxKeytermLen = 50
)

func transcribeGrok(ctx context.Context, apiKey string, pcm []byte, lang string, log *slog.Logger) (string, error) {
	t0 := time.Now()
	duration := float64(len(pcm)) / float64(avgBytesPerSec)
	model := appConfig.GrokModel
	if model == "" {
		model = "grok-voice-transcribe-2.0"
	}
	log.Info("[GROK] request start", "model", model, "duration", fmt.Sprintf("%.1fs", duration))

	wav := pcmToWAV(pcm)

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	w.WriteField("model", model)
	if lang != "" {
		w.WriteField("language", lang)
		w.WriteField("format", "true") // spoken numbers -> written form; needs language
	}
	n := 0
	for _, kt := range techTerms {
		if n >= grokMaxKeyterms {
			break
		}
		if len(kt) > grokMaxKeytermLen {
			continue
		}
		w.WriteField("keyterm", kt)
		n++
	}
	// xAI requires the file to be the last multipart field.
	fw, _ := w.CreateFormFile("file", "audio.wav")
	fw.Write(wav)
	w.Close()

	req, err := http.NewRequestWithContext(ctx, "POST", grokTranscribeURL, &body)
	if err != nil {
		return "", fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", w.FormDataContentType())

	resp, err := grokHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("HTTP: %w", err)
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return "", &httpStatusError{StatusCode: resp.StatusCode, Body: string(rb)}
	}

	var res struct{ Text string }
	if err := json.Unmarshal(rb, &res); err != nil {
		log.Error("[GROK] unmarshal failed", "err", err, "body", fmt.Sprintf("%.200q", string(rb)))
		return "", fmt.Errorf("unmarshal response: %w", err)
	}

	text := strings.TrimSpace(res.Text)
	snippet := text
	if len(snippet) > 80 {
		snippet = snippet[:80] + "..."
	}
	log.Info("[GROK] response received", "elapsed", time.Since(t0).Round(time.Millisecond), "keyterms", n, "text_len", len(text), "text", snippet)
	return text, nil
}
