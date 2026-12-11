package msgtranslate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func sptr(s string) *string { return &s }

func save(t *testing.T, path string, e CacheEntry) {
	t.Helper()
	if err := Save(context.Background(), path, e); err != nil {
		t.Fatal(err)
	}
}

func TestCachedEnglishEntryIsTreatedAsMiss(t *testing.T) {
	content := "The 504 comes from GitHub, not AG Man's own server. The check for new codex versions asks GitHub for the latest 100 codex releases."
	path := CachePath(t.TempDir(), CacheKey("m_bad", content))
	cost := 0.000193
	save(t, path, CacheEntry{Translation: content, Model: "claude-haiku-5-5", PromptVersion: promptVersion, CostUSD: &cost})
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadHit(path); ok {
		t.Fatal("english translation must be a miss")
	}
	save(t, path, CacheEntry{Translation: "504 錯誤來自 GitHub，已重新翻譯為繁體中文。", Model: "m", PromptVersion: promptVersion})
	hit, ok := LoadHit(path)
	if !ok || hit.Translation != "504 錯誤來自 GitHub，已重新翻譯為繁體中文。" {
		t.Fatal(hit, ok)
	}
	save(t, path, CacheEntry{Translation: "  ", Model: "m", PromptVersion: promptVersion})
	if _, ok := LoadHit(path); ok {
		t.Fatal("blank translation must be a miss")
	}
	if _, ok := LoadHit(filepath.Join(t.TempDir(), "none.json")); ok {
		t.Fatal("missing file")
	}
}

func TestCachedJapaneseEntryIsTreatedAsMiss(t *testing.T) {
	path := CachePath(t.TempDir(), "k")
	save(t, path, CacheEntry{Translation: "システムで予期しない状態が発生しました。", Model: "claude-haiku-5-5", PromptVersion: promptVersion})
	if _, ok := LoadHit(path); ok {
		t.Fatal("kana translation must be a miss")
	}
}

func TestKanaInSourceKeepsKanaTranslationCached(t *testing.T) {
	path := CachePath(t.TempDir(), "k")
	entry := func(head string) CacheEntry {
		return CacheEntry{PromptVersion: promptVersion, Translation: "使用者引用了「ありがとう」這句話，意思是謝謝。", SourceHead: &head}
	}
	save(t, path, entry("The user quoted 「ありがとう」, meaning thanks."))
	if _, ok := LoadHit(path); !ok {
		t.Fatal("kana in source keeps the hit")
	}
	save(t, path, entry("The user said thanks."))
	if _, ok := LoadHit(path); ok {
		t.Fatal("kana only in translation is a miss")
	}
}

func TestOldLowFidelityMarkerIsIgnored(t *testing.T) {
	path := CachePath(t.TempDir(), "k")
	save(t, path, CacheEntry{Rejected: sptr("low_fidelity"), RejectedAt: sptr("2026-01-01T00:00:00Z"), PromptVersion: promptVersion})
	if _, _, ok := LoadRejection(path); ok {
		t.Fatal("low_fidelity must not block")
	}
	save(t, path, CacheEntry{Rejected: sptr("untranslated"), RejectedTranslation: sptr("x"), PromptVersion: promptVersion, RejectDetail: &RejectDetail{Check: "untranslated", Attempts: 2}})
	reason, tr, ok := LoadRejection(path)
	if !ok || reason != "untranslated" || tr == nil || *tr != "x" {
		t.Fatal(reason, tr, ok)
	}
	if d := LoadRejectionDetail(path); d == nil || d.Check != "untranslated" || d.Attempts != 2 {
		t.Fatal(d)
	}
	save(t, path, CacheEntry{Rejected: sptr("untranslated"), Translation: "有譯文", PromptVersion: promptVersion})
	if _, _, ok := LoadRejection(path); ok {
		t.Fatal("a marker with a translation is not a rejection")
	}
	save(t, path, CacheEntry{Translation: "有譯文", PromptVersion: promptVersion})
	if _, _, ok := LoadRejection(path); ok {
		t.Fatal("no marker")
	}
	if LoadRejectionDetail(filepath.Join(t.TempDir(), "x.json")) != nil {
		t.Fatal("missing detail")
	}
}

func TestSaveKeepsExistingRetrosWhenEntryHasNone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "k.json")
	retro := Retro{At: "2026-01-01T00:00:00Z", MessageID: "m", BotID: "b", ProjectID: "p", Model: "claude-haiku-5-5", PromptVersion: promptVersion, Attempts: []AttemptLog{}, LocalChecks: map[string]any{}, Source: "s", Translation: "t"}
	save(t, path, CacheEntry{Translation: "舊譯文", Retros: []Retro{retro}})
	save(t, path, CacheEntry{Translation: "新譯文"})
	got, ok := LoadEntry(path)
	if !ok || got.Translation != "新譯文" || len(got.Retros) != 1 || !reflect.DeepEqual(got.Retros[0].MessageID, "m") {
		t.Fatal(got, ok)
	}
	other := retro
	other.MessageID = "m2"
	save(t, path, CacheEntry{Translation: "第三版", Retros: []Retro{other}})
	got, _ = LoadEntry(path)
	if len(got.Retros) != 1 || got.Retros[0].MessageID != "m2" {
		t.Fatal(got.Retros)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
}

func TestSaveOmitsEmptyFieldsLikeSerde(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.json")
	save(t, path, CacheEntry{Translation: "a<b>&", Model: "m", PromptVersion: "4"})
	raw, _ := os.ReadFile(path)
	if string(raw) != `{"translation":"a<b>&","model":"m","prompt_version":"4"}` {
		t.Fatal(string(raw))
	}
	cost := 0.5
	save(t, path, CacheEntry{Translation: "a", Model: "m", PromptVersion: "4", CostUSD: &cost, LowConfidence: true})
	raw, _ = os.ReadFile(path)
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m["cost_usd"] != 0.5 || m["low_confidence"] != true || strings.Contains(string(raw), "jev_prob") {
		t.Fatal(string(raw))
	}
}

func TestHitBody(t *testing.T) {
	cost := 0.1
	b := HitBody(CacheEntry{Translation: "t", Model: "m", CostUSD: &cost})
	if b["cached"] != true || b["translation"] != "t" || b["model"] != "m" || b["cost_usd"] != &cost || b["low_confidence"] != false {
		t.Fatal(b)
	}
	raw, _ := json.Marshal(b)
	if !strings.Contains(string(raw), `"jev_prob":null`) {
		t.Fatal(string(raw))
	}
}
