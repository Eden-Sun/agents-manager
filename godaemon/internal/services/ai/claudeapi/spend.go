package claudeapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	SpendFile      = "spend.jsonl"
	SpendTrimBytes = 512 * 1024
	SpendKeepDays  = 90
	spendReadCap   = 64 << 20
)

type SpendLog struct {
	Files ports.LocalFS
	Clock ports.Clock
	Path  string
}

func SpendPath(dataDir string) string { return filepath.Join(dataDir, "claude-api", SpendFile) }

type SpendEntry struct {
	At        string
	MicroUSD  int64
	Uncertain bool
}

func (s *SpendLog) Record(ctx context.Context, useCase, model string, usage *Usage) {
	s.record(ctx, useCase, model, usage)
}

func (s *SpendLog) RecordProvider(ctx context.Context, useCase, provider, model string, usage *Usage) {
	s.recordWith(ctx, useCase, provider, model, usage, true)
}

func (s *SpendLog) RecordUncertain(ctx context.Context, useCase, provider, model string) {
	if s == nil {
		return
	}
	line := map[string]any{"at": db.Now(), "use_case": useCase, "model": model, "provider": provider, "uncertain": true}
	if err := s.Append(ctx, line); err != nil {
		slog.Warn("claude api spend log write failed", "error", err)
	}
}

func (s *SpendLog) record(ctx context.Context, useCase, model string, usage *Usage) {
	if s == nil || usage == nil {
		return
	}
	provider := ProviderOfModel(model)
	if strings.HasPrefix(strings.TrimSpace(model), "gemini-") {
		provider = ProviderGemini
	}
	s.recordWith(ctx, useCase, provider, model, usage, provider == ProviderGemini)
}

func (s *SpendLog) recordWith(ctx context.Context, useCase, provider, model string, usage *Usage, uncertainIfUnpriced bool) {
	if s == nil || usage == nil {
		return
	}
	line := map[string]any{"at": db.Now(), "use_case": useCase, "model": model, "provider": provider}
	micro, ok := CostMicroUSD(model, *usage)
	if ok {
		line["microusd"] = micro
	} else if uncertainIfUnpriced {
		line["uncertain"] = true
	} else {
		return
	}
	if err := s.Append(ctx, line); err != nil {
		slog.Warn("claude api spend log write failed", "error", err)
	}
}

var spendWriteMu sync.Mutex

func (s *SpendLog) Append(ctx context.Context, line map[string]any) error {
	raw, err := serdejson.MarshalSorted(line)
	if err != nil {
		return err
	}
	if err := s.Files.MkdirAll(ctx, filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	spendWriteMu.Lock()
	defer spendWriteMu.Unlock()
	if st, err := s.Files.Stat(ctx, s.Path); err == nil && st.Size() > SpendTrimBytes {
		s.trim(ctx)
	}
	h, err := s.Files.OpenAppendPrivate(ctx, s.Path)
	if err != nil {
		return err
	}
	defer h.Close()
	return h.Append(ctx, append(raw, '\n'))
}

func (s *SpendLog) trim(ctx context.Context) {
	raw, err := s.Files.ReadFile(ctx, s.Path, spendReadCap)
	if err != nil {
		return
	}
	cutoff := rstime.Time{Instant: s.Clock.Now().UTC().Add(-SpendKeepDays * 24 * time.Hour)}
	var kept strings.Builder
	for _, l := range lines(string(raw)) {
		if at, _, _, ok := spendLine(l); ok && at.Compare(cutoff) >= 0 {
			kept.WriteString(l)
			kept.WriteByte('\n')
		}
	}
	_ = s.Files.WriteFileAtomic(ctx, s.Path, []byte(kept.String()), 0o600)
}

func lines(text string) []string {
	out := strings.Split(text, "\n")
	if n := len(out); n > 0 && out[n-1] == "" {
		out = out[:n-1]
	}
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}

func spendObject(l string) (map[string]any, bool) {
	var v any
	if serdejson.Unmarshal([]byte(l), &v) != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

func spendProvider(l string) string {
	if m, ok := spendObject(l); ok {
		if p, ok := m["provider"].(string); ok {
			return p
		}
	}
	return ProviderAnthropic
}

func spendLine(l string) (rstime.Time, int64, bool, bool) {
	m, _ := spendObject(l)
	raw, _ := m["at"].(string)
	at, ok := rstime.ParseRFC3339(raw)
	if !ok {
		return rstime.Time{}, 0, false, false
	}
	if uncertain, _ := m["uncertain"].(bool); uncertain {
		return at, 0, true, true
	}
	n, _ := m["microusd"].(json.Number)
	micro, err := n.Int64()
	if err != nil {
		return rstime.Time{}, 0, false, false
	}
	return at, micro, false, true
}

func ReadSpendSince(ctx context.Context, files ports.LocalFS, dataDir string, since rstime.Time) []SpendEntry {
	return ReadProviderSpendSince(ctx, files, dataDir, since, ProviderAnthropic)
}

func ReadProviderSpendSince(ctx context.Context, files ports.LocalFS, dataDir string, since rstime.Time, provider string) []SpendEntry {
	raw, err := files.ReadFile(ctx, SpendPath(dataDir), spendReadCap)
	if err != nil {
		return nil
	}
	var out []SpendEntry
	for _, l := range lines(string(raw)) {
		if spendProvider(l) != provider {
			continue
		}
		if at, micro, uncertain, ok := spendLine(l); ok && at.Compare(since) >= 0 {
			out = append(out, SpendEntry{At: at.ISOMillis(), MicroUSD: micro, Uncertain: uncertain})
		}
	}
	return out
}
