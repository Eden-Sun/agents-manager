package runaux

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	NewModelsScanEvery = 6 * time.Hour
	NewModelsScanFirst = 120 * time.Second
	newModelsPageLimit = 1000
	newModelsMaxPages  = 20
	newModelsSeenFile  = "models-seen.json"
	newModelsSwitchKey = "new_models"
)

type IDSet map[string]struct{}

type Seen map[string]IDSet

type Fetched struct {
	Codex  IDSet
	Claude IDSet
}

type ModelsPage struct {
	IDs     []string
	HasMore bool
	LastID  *string
}

type ClaudeModelsAPI interface {
	ModelsPage(ctx context.Context, key string, after *string) (any, error)
}

type ClaudeKeySource interface {
	ClaudeKeyFile(ctx context.Context) string
	ReadKey(ctx context.Context, path string) (string, error)
}

type ModelListSource interface {
	List(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error)
}

type PushSink interface {
	SettingEnabled(ctx context.Context, key string) bool
	SendPlain(ctx context.Context, payload map[string]any)
}

type HostNamer interface {
	Names(ctx context.Context) []string
}

type NewModelsScanner struct {
	Files     ports.LocalFS
	DataDir   string
	Hosts     HostNamer
	Models    ModelListSource
	ClaudeAPI ClaudeModelsAPI
	Keys      ClaudeKeySource
	Push      PushSink

	keyMissing sync.Once
}

func idSetOf(ids ...string) IDSet {
	s := IDSet{}
	for _, id := range ids {
		s[id] = struct{}{}
	}
	return s
}

func sortedIDs(s IDSet) []string {
	out := make([]string, 0, len(s))
	for id := range s {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func loadSeen(ctx context.Context, files ports.LocalFS, dir string) Seen {
	data, err := files.ReadFile(ctx, filepath.Join(dir, newModelsSeenFile), maxLastKnownBytes)
	if err != nil {
		return Seen{}
	}
	var raw map[string][]string
	if err := serdejson.UnmarshalString(string(data), &raw); err != nil {
		return Seen{}
	}
	out := Seen{}
	for kind, ids := range raw {
		out[kind] = idSetOf(ids...)
	}
	return out
}

func saveSeen(ctx context.Context, files ports.LocalFS, dir string, seen Seen) {
	raw := make(map[string][]string, len(seen))
	for kind, ids := range seen {
		raw[kind] = sortedIDs(ids)
	}
	text, err := encodeJSON(raw)
	if err != nil {
		return
	}
	_ = files.WriteFileAtomic(ctx, filepath.Join(dir, newModelsSeenFile), []byte(text), 0o600)
}

func absorb(seen Seen, kind string, ids IDSet) []string {
	known, ok := seen[kind]
	if !ok {
		copied := IDSet{}
		for id := range ids {
			copied[id] = struct{}{}
		}
		seen[kind] = copied
		return nil
	}
	var added []string
	for id := range ids {
		if _, ok := known[id]; !ok {
			added = append(added, id)
		}
		known[id] = struct{}{}
	}
	sort.Strings(added)
	return added
}

func kindLabel(kind string) string {
	switch kind {
	case "codex":
		return "Codex"
	case "claude":
		return "Claude"
	default:
		return kind
	}
}

func newModelsNotice(kind string, added []string) map[string]any {
	return map[string]any{
		"title": "新模型上線",
		"body":  kindLabel(kind) + "：" + strings.Join(added, "、"),
		"tag":   "new-model:" + kind + ":" + strings.Join(added, ","),
		"url":   "/",
	}
}

func scanNewModels(seen Seen, fetched Fetched, pushEnabled bool) []map[string]any {
	var out []map[string]any
	for _, src := range []struct {
		kind string
		ids  IDSet
	}{{"codex", fetched.Codex}, {"claude", fetched.Claude}} {
		if src.ids == nil {
			continue
		}
		added := absorb(seen, src.kind, src.ids)
		if pushEnabled && len(added) > 0 {
			out = append(out, newModelsNotice(src.kind, added))
		}
	}
	return out
}

func codexUnion(ctx context.Context, hosts []string, list func(ctx context.Context, host string) (any, error)) IDSet {
	ids := IDSet{}
	anyOK := false
	for _, host := range hosts {
		v, err := list(ctx, host)
		if err != nil {
			slog.Warn("新模型掃描：codex 清單抓取失敗，跳過這台", "host", host, "error", err.Error())
			continue
		}
		anyOK = true
		for id := range modelIDs(v) {
			ids[id] = struct{}{}
		}
	}
	if !anyOK {
		return nil
	}
	return ids
}

func modelIDs(v any) IDSet {
	ids := IDSet{}
	list, _ := listAt(v, "models")
	for _, m := range list {
		if id, ok := strAt(m, "id"); ok {
			ids[id] = struct{}{}
		}
	}
	return ids
}

func collectClaudePages(ctx context.Context, get func(ctx context.Context, after *string) (ModelsPage, error)) (IDSet, error) {
	ids := IDSet{}
	var after *string
	for i := 0; i < newModelsMaxPages; i++ {
		page, err := get(ctx, after)
		if err != nil {
			return nil, err
		}
		for _, id := range page.IDs {
			ids[id] = struct{}{}
		}
		if !page.HasMore {
			return ids, nil
		}
		if page.LastID == nil || (after != nil && *page.LastID == *after) {
			return nil, errors.New("models 分頁沒有前進（has_more 但缺 last_id）")
		}
		after = page.LastID
	}
	return nil, fmt.Errorf("models 分頁超過 %d 頁", newModelsMaxPages)
}

func parseModelsPage(v any) (ModelsPage, error) {
	data, ok := listAt(v, "data")
	if !ok {
		return ModelsPage{}, errors.New("models 回應缺 data")
	}
	page := ModelsPage{IDs: []string{}}
	for _, m := range data {
		if id, ok := strAt(m, "id"); ok {
			page.IDs = append(page.IDs, id)
		}
	}
	page.HasMore, _ = boolAt(v, "has_more")
	if last, ok := strAt(v, "last_id"); ok {
		page.LastID = &last
	}
	return page, nil
}

func (s *NewModelsScanner) keyOrSkip(ctx context.Context, path string) (string, bool) {
	key, err := s.Keys.ReadKey(ctx, path)
	if err != nil {
		s.keyMissing.Do(func() {
			slog.Info("新模型掃描：沒有可用的 Anthropic 金鑰，略過 claude", "error", err.Error())
		})
		return "", false
	}
	return key, true
}

func (s *NewModelsScanner) fetchClaude(ctx context.Context) IDSet {
	key, ok := s.keyOrSkip(ctx, s.Keys.ClaudeKeyFile(ctx))
	if !ok {
		return nil
	}
	ids, err := collectClaudePages(ctx, func(ctx context.Context, after *string) (ModelsPage, error) {
		raw, err := s.ClaudeAPI.ModelsPage(ctx, key, after)
		if err != nil {
			return ModelsPage{}, err
		}
		return parseModelsPage(raw)
	})
	if err != nil {
		slog.Warn("新模型掃描：claude 清單抓取失敗", "error", err.Error())
		return nil
	}
	return ids
}

func (s *NewModelsScanner) fetchCodex(ctx context.Context) IDSet {
	return codexUnion(ctx, s.Hosts.Names(ctx), func(ctx context.Context, host string) (any, error) {
		return s.Models.List(ctx, host, "codex", nil, true)
	})
}

func (s *NewModelsScanner) Run(ctx context.Context) {
	fetched := Fetched{Codex: s.fetchCodex(ctx), Claude: s.fetchClaude(ctx)}
	enabled := s.Push.SettingEnabled(ctx, newModelsSwitchKey)
	seen := loadSeen(ctx, s.Files, s.DataDir)
	payloads := scanNewModels(seen, fetched, enabled)
	if fetched.Codex != nil || fetched.Claude != nil {
		saveSeen(ctx, s.Files, s.DataDir, seen)
	}
	for _, p := range payloads {
		s.Push.SendPlain(ctx, p)
	}
}
