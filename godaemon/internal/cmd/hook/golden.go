package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/golden"
)

const (
	envGoldenRecordDir     = "AM_GOLDEN_RECORD_DIR"
	envGoldenRedactContent = "AM_GOLDEN_REDACT_CONTENT"
)

type goldenRecorder struct {
	dir    string
	redact bool
	norm   *golden.Normalizer
}

func goldenFromEnv() *goldenRecorder {
	dir := strings.TrimSpace(os.Getenv(envGoldenRecordDir))
	if dir == "" {
		return nil
	}
	redact := true
	if b, ok := parseEnvBool(os.Getenv(envGoldenRedactContent)); ok {
		redact = b
	}
	return &goldenRecorder{dir: dir, redact: redact, norm: golden.NewNormalizer(redact)}
}

func parseEnvBool(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

func (g *goldenRecorder) redactText(s string) any {
	if s == "" {
		return nil
	}
	if json.Valid([]byte(s)) {
		if v, err := golden.DecodeJSON([]byte(s)); err == nil {
			return g.norm.RedactValue(v)
		}
	}
	if g.redact {
		return golden.ContentDigest(s)
	}
	return g.norm.NormalizeString(s)
}

func (g *goldenRecorder) recordHook(provider, event, bot, stdin, stdout string) {
	line := map[string]any{
		"seq":       uint64(1),
		"kind":      "hook",
		"provider":  provider,
		"event":     event,
		"bot":       g.norm.NormalizeString(bot),
		"stdin":     g.redactText(stdin),
		"stdout":    g.redactText(stdout),
		"exit_code": 0,
	}
	encoded, err := encodeJSON(line)
	if err != nil {
		return
	}
	if err := os.MkdirAll(g.dir, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(g.dir, "hook.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	if f.Chmod(0o600) != nil {
		return
	}
	_, _ = f.Write([]byte(encoded + "\n"))
}
