package hook

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
)

const (
	bomRune      = "\uFEFF"
	maxPayload   = 1024 * 1024
	agyTailBytes = 2 * 1024 * 1024
	stdinBudget  = 800 * time.Millisecond
)

func stripBOM(s string) string {
	for strings.HasPrefix(s, bomRune) {
		s = s[len(bomRune):]
	}
	return s
}

func parsePayload(text string) map[string]any {
	dec := json.NewDecoder(strings.NewReader(stripBOM(text)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err == nil {
		if _, err := dec.Token(); err == io.EOF {
			if m, ok := v.(map[string]any); ok {
				return m
			}
		}
	}
	return map[string]any{"raw": text}
}

func enrichAgyPayload(payload map[string]any, event string) {
	eventName := strings.TrimSpace(event)
	if eventName == "" {
		v, ok := payload["hookEventName"]
		if !ok {
			v = payload["hook_event_name"]
		}
		s, _ := v.(string)
		eventName = strings.TrimSpace(s)
	}
	if eventName != "" {
		payload["hookEventName"] = eventName
	}
	if eventName != "Stop" {
		return
	}
	path, ok := payload["transcriptPath"].(string)
	if !ok || !strings.HasSuffix(path, ".jsonl") {
		return
	}
	tail, err := agy.ReadTail(path, agyTailBytes)
	if err != nil {
		return
	}
	if n, ok := agy.LastInputTokens(tail); ok {
		payload["lastInputTokens"] = n
	}
	ex := agy.LastExchange(tail)
	if ex.HasAssist {
		payload["lastAssistantMessage"] = ex.Assistant
	}
	if ex.HasUser {
		payload["lastUserMessage"] = ex.User
	}
}

func hookBody(bot, provider string, payload map[string]any, receivedAt string, truncated bool, runID *string) map[string]any {
	body := map[string]any{
		"bot_id":      bot,
		"provider":    provider,
		"payload":     payload,
		"received_at": receivedAt,
		"truncated":   truncated,
	}
	if runID != nil {
		if r := strings.TrimSpace(*runID); r != "" {
			body["run_id"] = r
		}
	}
	return body
}

func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	end := limit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func readStdinCapped(stdin io.Reader, budget time.Duration) (string, bool) {
	type result struct {
		text      string
		truncated bool
	}
	ch := make(chan result, 1)
	go func() {
		buf, _ := io.ReadAll(io.LimitReader(stdin, maxPayload+1))
		truncated := len(buf) > maxPayload
		if truncated {
			buf = buf[:maxPayload]
		}
		s := lossyUTF8(buf)
		if truncated {
			s = truncateUTF8(s, maxPayload)
		}
		ch <- result{text: s, truncated: truncated}
	}()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.text, r.truncated
	case <-timer.C:
		return "", false
	}
}

func lossyUTF8(b []byte) string {
	out := make([]byte, 0, len(b))
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r != utf8.RuneError || size != 1 {
			out = append(out, b[:size]...)
			b = b[size:]
			continue
		}
		out = utf8.AppendRune(out, utf8.RuneError)
		b = b[invalidSubpartLen(b):]
	}
	return string(out)
}

func invalidSubpartLen(b []byte) int {
	var need int
	switch c := b[0]; {
	case c >= 0xC2 && c <= 0xDF:
		need = 2
	case c >= 0xE0 && c <= 0xEF:
		need = 3
	case c >= 0xF0 && c <= 0xF4:
		need = 4
	default:
		return 1
	}
	n := 1
	for n < need && n < len(b) {
		lo, hi := byte(0x80), byte(0xBF)
		if n == 1 {
			switch b[0] {
			case 0xE0:
				lo = 0xA0
			case 0xED:
				hi = 0x9F
			case 0xF0:
				lo = 0x90
			case 0xF4:
				hi = 0x8F
			}
		}
		if b[n] < lo || b[n] > hi {
			break
		}
		n++
	}
	return n
}

func nowRFC3339() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func encodeJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func dataDirFrom(env string) string {
	if env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".agents-manager"
	}
	return filepath.Join(home, ".config", "agents-manager")
}

func resolveDataDir(arg string) string {
	if strings.TrimSpace(arg) != "" {
		return arg
	}
	return dataDirFrom(os.Getenv("AM_DATA_DIR"))
}
