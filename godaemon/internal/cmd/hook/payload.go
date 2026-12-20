package hook

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/appdir"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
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

type runEnv struct {
	runID *string
	vars  map[string]string
	err   error
}

func loadRunEnv(path string) runEnv {
	if strings.TrimSpace(path) == "" {
		return runEnv{}
	}
	re := runEnv{vars: map[string]string{}}
	if base := filepath.Base(path); base != "/" && base != "." {
		re.runID = &base
	}
	data, err := os.ReadFile(path)
	if err != nil {
		re.err = err
		return re
	}
	if !utf8.Valid(data) {
		re.err = errors.New("stream did not contain valid UTF-8")
		return re
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if k, v, ok := strings.Cut(line, "="); ok {
			re.vars[k] = v
		}
	}
	return re
}

func (e runEnv) lookup(key string) (string, bool) {
	if v, ok := e.vars[key]; ok {
		return v, true
	}
	return os.LookupEnv(key)
}

func (e runEnv) runIDValue() *string {
	if e.runID != nil {
		return e.runID
	}
	if v, ok := os.LookupEnv("AM_RUN_ID"); ok {
		return &v
	}
	return nil
}

func (e runEnv) port() int {
	if v, ok := e.lookup("AM_PORT"); ok {
		if p, err := strconv.ParseUint(v, 10, 16); err == nil {
			return int(p)
		}
	}
	return defaultPort
}

func enrichMusePayload(payload map[string]any, re runEnv) {
	var home *string
	if h, err := os.UserHomeDir(); err == nil {
		home = &h
	}
	xdg, _ := re.lookup("XDG_DATA_HOME")
	dir, _ := muse.DataDir(xdg, home)
	muse.Enrich(payload, dir)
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
		defer gosafe.Recover("hook.readStdinCapped")
		buf, _ := io.ReadAll(io.LimitReader(stdin, maxPayload+1))
		truncated := len(buf) > maxPayload
		if truncated {
			buf = buf[:maxPayload]
		}
		s := utf8lossy.String(buf)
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
	dir, err := appdir.Dir()
	if err != nil {
		return ".agents-manager"
	}
	return dir
}

func resolveDataDir(arg string) string {
	if strings.TrimSpace(arg) != "" {
		return arg
	}
	return dataDirFrom(os.Getenv("AM_DATA_DIR"))
}
