package resetsnooze

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func store(t *testing.T) Store {
	return Store{FS: localfs.New(), Dir: t.TempDir()}
}

func TestExpiredSnoozeIsPrunedAndLiveOneIsReported(t *testing.T) {
	ctx := context.Background()
	s := store(t)
	if _, err := s.Set(ctx, "m4p/codex:co0", at(t, "2026-11-19T11:00:00Z"), at(t, "2026-11-19T10:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.SnoozedUntil(ctx, "m4p/codex:co0", at(t, "2026-11-19T10:30:00Z")); !ok || got != "2026-11-19T11:00:00.000Z" {
		t.Fatalf("%q %v", got, ok)
	}
	if _, ok := s.SnoozedUntil(ctx, "m4p/codex:co0", at(t, "2026-11-19T11:00:00Z")); ok {
		t.Fatal("到期即失效")
	}
	if len(s.Load(ctx, at(t, "2026-11-19T12:00:00Z"))) != 0 {
		t.Fatal("過期的已清掉")
	}
	raw, err := os.ReadFile(filepath.Join(s.Dir, "reset-offer-snooze.json"))
	if err != nil || string(raw) != "{}" {
		t.Fatalf("the pruned map is written back: %q %v", raw, err)
	}
}

func TestClearRemovesAndReportsPresence(t *testing.T) {
	ctx := context.Background()
	s := store(t)
	if _, err := s.Set(ctx, "codex", at(t, "2026-11-22T10:00:00Z"), at(t, "2026-11-19T10:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Clear(ctx, "codex", at(t, "2026-11-19T10:00:00Z")); err != nil || !ok {
		t.Fatal("present")
	}
	if ok, err := s.Clear(ctx, "codex", at(t, "2026-11-19T10:00:00Z")); err != nil || ok {
		t.Fatal("gone")
	}
}

func TestSettingASnoozeForgetsOnlyThatKeysPushedResets(t *testing.T) {
	ctx := context.Background()
	s := store(t)
	seen := filepath.Join(s.Dir, "push-reset-seen.json")
	if err := os.WriteFile(seen, []byte(`{"codex|1":5,"codex:co1|2":6,"codexx|3":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Set(ctx, "codex", at(t, "2026-11-20T10:00:00Z"), at(t, "2026-11-19T10:00:00Z")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(seen)
	if string(raw) != `{"codex:co1|2":6,"codexx|3":7}` {
		t.Fatalf("%s", raw)
	}
	info, _ := os.Stat(filepath.Join(s.Dir, "reset-offer-snooze.json"))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("written private: %v", info.Mode())
	}
}

func TestAnnotateAndSnoozedKeys(t *testing.T) {
	ctx := context.Background()
	s := store(t)
	now := at(t, "2026-11-19T10:00:00Z")
	if _, err := s.Set(ctx, "m4p/codex:co0", now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	snap := map[string]any{"kinds": map[string]any{"m4p/codex:co0": map[string]any{}, "codex": map[string]any{}}}
	s.Annotate(ctx, snap, now)
	kinds := snap["kinds"].(map[string]any)
	if kinds["m4p/codex:co0"].(map[string]any)["reset_offer_snoozed_until"] != "2026-11-19T11:00:00.000Z" || len(kinds["codex"].(map[string]any)) != 0 {
		t.Fatalf("%v", kinds)
	}
	if k := s.SnoozedKeys(ctx, now); len(k) != 1 || !k["m4p/codex:co0"] {
		t.Fatalf("%v", k)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "reset-offer-snooze.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(s.Load(ctx, now)) != 0 {
		t.Fatal("a broken file reads as empty")
	}
}

func TestRustSourceIsVerbatim(t *testing.T) {
	b, err := os.ReadFile("../../../daemon/src/reset_offer_snooze.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, lit := range []string{
		`pub(crate) const SNOOZE_HOURS: [i64; 3] = [1, 24, 72];`,
		`dir.join("reset-offer-snooze.json")`,
		`let file = dir.join("push-reset-seen.json");`,
		`let prefix = format!("{key}|");`,
		`cell.insert("reset_offer_snoozed_until".into(), json!(until));`,
		`.filter(|(_, until)| db::cmp_ts(until, &now_s).is_gt())`,
		`if live.len() != all.len() {`,
	} {
		if !strings.Contains(src, lit) {
			t.Errorf("reset_offer_snooze.rs drifted: %s", lit)
		}
	}
	if SnoozeHours != [3]int64{1, 24, 72} {
		t.Error("snooze hours drifted")
	}
}
