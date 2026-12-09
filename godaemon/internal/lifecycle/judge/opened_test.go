package judge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func openedRow(number int64) triageledger.Row {
	return triageledger.Row{
		Kind:    "claude",
		Version: "2.1.277",
		Status:  "published",
		Entries: []triageledger.Entry{{ID: "e1", Text: "The limit line is matched inside a diff", Bucket: "kept"}},
		Verdicts: json.RawMessage(`{"issues":[{"entry_ids":["e1"],"triage":"adopt","title":"quota banner is parsed inside source",` +
			`"goal":"stop matching the limit line inside printed source in daemon/src/lifecycle/screen.rs",` +
			`"suggestion":"tighten the matcher","acceptance":"a diff containing the line is not a hit"}]}`),
		Issues: []triageledger.IssueRef{{
			Marker:   triageledger.Marker("claude", "2.1.277", []string{"e1"}),
			EntryIDs: []string{"e1"},
			Number:   number,
			URL:      "https://example.test/issues/404",
			Created:  "2026-09-25T00:00:00.000Z",
		}},
	}
}

func TestHasNewIssueCountsOnlyNewNonCommentIssues(t *testing.T) {
	row := openedRow(404)
	if !hasNewIssue(nil, row) {
		t.Fatal("a new issue in the ledger must count even when nothing was created by the caller")
	}
	if hasNewIssue(row.Issues, row) {
		t.Fatal("an issue that was already there is not new")
	}
	comment := openedRow(404)
	comment.Issues[0].Comment = true
	if hasNewIssue(nil, comment) {
		t.Fatal("a comment is not an opened issue")
	}
}

func TestAnOpenedIssueIsComparedTheSameWay(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.81))
	seedBot(t, env.store, "bot-parent", pTest, "parent", "claude", "", "")
	wt := filepath.Join(t.TempDir(), "sib")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	writeBranchFile(t, wt, "fix/quota-g404")
	seedChildRun(t, env.store, "bot-sib", pTest, "bot-parent", "sib", wt, "舊快照蓋掉額度")
	row := openedRow(404)
	cands := openedCandidates(nil, row)
	if len(cands) != 1 || cands[0].Key != "issue:404" {
		t.Fatalf("candidates = %+v", cands)
	}
	if !strings.Contains(cands[0].Summary, "screen.rs") && !containsString(cands[0].Touches, "daemon/src/lifecycle/screen.rs") {
		t.Fatalf("candidate lost the touched file: %+v", cands[0])
	}
	if err := env.svc.CheckOpened(context.Background(), listedCfg(true, true), env.deps, []string{pTest}, nil, row); err != nil {
		t.Fatal(err)
	}
	if env.llm.count() != 2 {
		t.Fatalf("judge calls = %d, want 2 (the sibling's branch card and its title card)", env.llm.count())
	}
	if rows := sameRows(t, env.store); len(rows) != 2 || rows[0].jev == nil || *rows[0].jev != 0.81 {
		t.Fatalf("rows = %+v", rows)
	}
	if blob := bodiesText(t, env.llm); !strings.Contains(blob, "fix/quota-g404") && !strings.Contains(blob, "#404") {
		t.Fatalf("the sibling's work was not sent: %s", blob)
	}
	if n := len(inboxPayloads(t, env.store, "judge_same_work")); n != 2 {
		t.Fatalf("hints = %d, want 2", n)
	}
	if err := env.svc.CheckOpened(context.Background(), listedCfg(true, true), env.deps, []string{pTest}, row.Issues, row); err != nil {
		t.Fatal(err)
	}
	if env.llm.count() != 2 {
		t.Fatal("an issue that was already on the ledger was compared again")
	}
}

func TestAnOpenedIssueIsOnlyComparedWithTheConfiguredProjectIDs(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.81))
	seedBot(t, env.store, "bot-parent", pTest, "parent", "claude", "", "")
	wt := filepath.Join(t.TempDir(), "sib")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	seedChildRun(t, env.store, "bot-sib", pTest, "bot-parent", "sib", wt, "舊快照蓋掉額度")
	row := openedRow(404)
	if err := env.svc.CheckOpened(context.Background(), listedCfg(true, true), env.deps, nil, nil, row); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.CheckOpened(context.Background(), listedCfg(true, true), env.deps, []string{"no-such-project"}, nil, row); err != nil {
		t.Fatal(err)
	}
	if env.llm.count() != 0 {
		t.Fatalf("judge calls = %d, want 0 when no configured project is live", env.llm.count())
	}
}
