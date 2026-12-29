package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAResumedCodexSessionEndingInACompactionIsNotListedAsWarm(t *testing.T) {
	for _, host := range []string{"local", "test-host"} {
		t.Run(host, func(t *testing.T) {
			w := coldResumedWorld(t, host)
			raw, err := os.ReadFile("../../internal/promptcache/testdata/codex_compacted_rollout.jsonl")
			if err != nil {
				t.Fatal(err)
			}
			text := strings.Replace(string(raw), "2026-12-28T16:52:07.738Z", time.Now().UTC().Add(-5*time.Minute).Format(time.RFC3339), 1)
			w.e.text = text
			if err := os.WriteFile(filepath.Join(w.home, ".codex/sessions/2026/10/02/rollout-x-session-old.jsonl"), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			wireExec(t, w.c, `DELETE FROM turns WHERE id='cache-t'`)
			w.refresh()
			if pc := w.shown(); pc == nil || pc["warm"] != false || pc["recache_tokens_if_cold"] != int64(95235) {
				t.Fatal(pc)
			}
			run := w.run()
			if at, current := w.c.lcTurn.ledger.PromptCache().ResumedCall(run.ID, run.NativeSessionID, run.ResumeSessionID); at != nil || !current {
				t.Fatal("a compaction counts as a warm call", at, current)
			}
			if line := w.kids(); strings.Contains(line, "還剩約") {
				t.Fatal(line)
			}
		})
	}
}
