package judge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const pTest = "P1"

type sameRow struct {
	jev     *float64
	err     *string
	cleared *string
	matched string
	botID   string
	runID   string
}

func sameRows(t *testing.T, store *db.CoreStore) []sameRow {
	t.Helper()
	var out []sameRow
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT jev_same_work, error, cleared_at, matched_line, bot_id, run_id FROM judge_shadow WHERE regex_verdict = 'same_work' ORDER BY at, id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r sameRow
			if err := rows.Scan(&r.jev, &r.err, &r.cleared, &r.matched, &r.botID, &r.runID); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func sourcesOf(t *testing.T, rows []sameRow) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, r := range rows {
		var v map[string]any
		if json.Unmarshal([]byte(r.matched), &v) == nil {
			if s, ok := v["source"].(string); ok {
				out[s] = true
			}
		}
	}
	return out
}

type collisionEnv struct {
	svc   *Service
	store *db.CoreStore
	llm   *scriptedLLM
	deps  *fakeDeps
}

func newCollisionEnv(t *testing.T, reply func(map[string]any) ([]byte, error)) *collisionEnv {
	t.Helper()
	llm := &scriptedLLM{reply: reply}
	svc, store, _ := newRig(t, llm)
	seedProject(t, store, pTest, "agents-manager")
	return &collisionEnv{svc: svc, store: store, llm: llm, deps: &fakeDeps{keyReady: true}}
}

func sameReply(p float64) func(map[string]any) ([]byte, error) {
	return noulReply(sameWorkQuestion, p)
}

func listedCfg(enabled bool, listed bool) Config {
	if listed {
		return cfgFor(enabled, pTest)
	}
	return cfgFor(enabled, "not-this-project")
}

func writeBranchFile(t *testing.T, dir, branch string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func seedChildRun(t *testing.T, store *db.CoreStore, bot, project, parent, name, cwd, title string) {
	t.Helper()
	seedBot(t, store, bot, project, name, "claude", parent, cwd)
	seedRun(t, store, "run-"+bot, bot, "running", "idle", "pane-"+bot, title)
}

func claimAskFor(caller, childBot string) ClaimAsk {
	issue := uint64(1330)
	return ClaimAsk{ProjectID: pTest, Caller: caller, Issue: &issue, Title: "修卡住的畫面判斷", Child: "newbie", ChildBotID: childBot, ClaimID: "claim-1330", Branch: "fix/newbie-g1330"}
}

func claimSetup(t *testing.T, env *collisionEnv, siblingTitle string) string {
	t.Helper()
	seedBot(t, env.store, "bot-parent", pTest, "parent", "claude", "", "")
	wt := filepath.Join(t.TempDir(), "claim-sib")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	seedChildRun(t, env.store, "bot-sib", pTest, "bot-parent", "sib", wt, siblingTitle)
	seedBot(t, env.store, "bot-newbie", pTest, "newbie", "claude", "bot-parent", "")
	return "bot-parent"
}

func bodiesText(t *testing.T, llm *scriptedLLM) string {
	t.Helper()
	llm.mu.Lock()
	defer llm.mu.Unlock()
	b, err := json.Marshal(llm.bodies)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func waitTimeout(t *testing.T, what string, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out: %s", what)
	}
}

func TestTheSamePairRaceAsksOnceAndPushesOneHint(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.8))
	seedBot(t, env.store, "bot-caller", pTest, "caller", "claude", "", "")
	seedBot(t, env.store, "bot-other", pTest, "other", "claude", "", "")
	seedAssignment(t, env.store, "asg-existing", "bot-other", "修正同一個 Jev 撞題檢查的競態 #1499", "queued", 1)
	pair := "claim:bot-caller:1499|asg:asg-existing"
	var arrive sync.WaitGroup
	arrive.Add(2)
	env.svc.afterAsked = func(p string) {
		if p == pair {
			arrive.Done()
			arrive.Wait()
		}
	}
	issue := uint64(1499)
	ask := ClaimAsk{ProjectID: pTest, Caller: "bot-caller", Issue: &issue, Title: "修正同一個 Jev 撞題檢查的競態 #1499", Child: "candidate"}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- env.svc.CheckClaim(context.Background(), listedCfg(true, true), env.deps, ask)
		}()
	}
	waitTimeout(t, "race", &wg)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := env.llm.count(); n != 1 {
		t.Fatalf("jev requests = %d, want 1", n)
	}
	if rows := sameRows(t, env.store); len(rows) != 1 {
		t.Fatalf("ledger rows = %d, want 1", len(rows))
	}
	if n := len(inboxPayloads(t, env.store, "judge_same_work")); n != 1 {
		t.Fatalf("hints = %d, want 1", n)
	}
}

func TestDifferentPairsReachTheModelWhileTheOtherRequestIsPending(t *testing.T) {
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	env := newCollisionEnv(t, func(body map[string]any) ([]byte, error) {
		arrived <- struct{}{}
		<-release
		return sameReply(0.8)(body)
	})
	seedBot(t, env.store, "bot-caller", pTest, "caller", "claude", "", "")
	seedBot(t, env.store, "bot-other", pTest, "other", "claude", "", "")
	seedAssignment(t, env.store, "asg-existing", "bot-other", "修正撞題並行認領問題 #1499", "queued", 1)
	mk := func(issue uint64) ClaimAsk {
		return ClaimAsk{ProjectID: pTest, Caller: "bot-caller", Issue: &issue, Title: "檢查獨立工作", Child: "candidate"}
	}
	var wg sync.WaitGroup
	for _, issue := range []uint64{14991, 14992} {
		wg.Add(1)
		go func(a ClaimAsk) {
			defer wg.Done()
			if err := env.svc.CheckClaim(context.Background(), listedCfg(true, true), env.deps, a); err != nil {
				t.Error(err)
			}
		}(mk(issue))
	}
	for i := 0; i < 2; i++ {
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			t.Fatal("the second pair did not reach the model while the first was pending")
		}
	}
	close(release)
	waitTimeout(t, "two pairs", &wg)
	if n := len(sameRows(t, env.store)); n != 2 {
		t.Fatalf("ledger rows = %d, want 2", n)
	}
	if n := len(inboxPayloads(t, env.store, "judge_same_work")); n != 2 {
		t.Fatalf("hints = %d, want 2", n)
	}
}

func TestOverlapAtOrAboveHalfHintsAndRecordsWithoutBlocking(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.72))
	seedBot(t, env.store, "bot-parent", pTest, "parent", "claude", "", "")
	wt := filepath.Join(t.TempDir(), "wt")
	writeBranchFile(t, wt, "fix/other-g557")
	seedChildRun(t, env.store, "bot-sib", pTest, "bot-parent", "sib", wt, "卡住的畫面判斷")
	seedAssignment(t, env.store, "old-557", "bot-sib", "實作 #557：派工時比對同專案在跑的工作 daemon/src/judge.rs", "queued", 1)
	seedBot(t, env.store, "bot-top", pTest, "top", "claude", "", "")
	seedRun(t, env.store, "run-top", "bot-top", "stopped", "idle", "pane-top", "不要比對這個 #999")
	seedBot(t, env.store, "bot-newbie", pTest, "newbie", "claude", "bot-parent", "")
	seedRun(t, env.store, "run-newbie", "bot-newbie", "running", "idle", "pane-newbie", "自己上一件 SELF-TITLE")
	seedAssignment(t, env.store, "own-old", "bot-newbie", "SELF-ASSIGNMENT 還沒驗收", "queued", 1)
	seedAssignment(t, env.store, "new-557", "bot-newbie", "開票與派工的撞題提示，跟 #557 是同一件事，改 daemon/src/judge/collision.rs Bearer super-secret-token", "queued", 1)
	ctx := context.Background()
	if err := env.svc.CheckAssignment(ctx, listedCfg(true, true), env.deps, "new-557"); err != nil {
		t.Fatal(err)
	}
	if st := assignmentStatus(t, env.store, "new-557"); st != "queued" {
		t.Fatalf("status = %s, want queued", st)
	}
	blob := bodiesText(t, env.llm)
	for _, want := range []string{SameWorkQuestion, SameWorkFocus, "daemon/src/judge.rs"} {
		if !strings.Contains(blob, want) {
			t.Fatalf("request lacks %q", want)
		}
	}
	for _, bad := range []string{"\"collision\"", "bot-newbie", "\"P1\"", "super-secret-token", "#999", "不要比對", "SELF-TITLE", "SELF-ASSIGNMENT"} {
		if strings.Contains(blob, bad) {
			t.Fatalf("request leaks %q", bad)
		}
	}
	rows := sameRows(t, env.store)
	for _, r := range rows {
		if r.jev == nil || *r.jev != 0.72 || r.err != nil || r.cleared != nil {
			t.Fatalf("row = %+v", r)
		}
	}
	src := sourcesOf(t, rows)
	for _, want := range []string{"claimed_issue", "child_title", "worktree_branch"} {
		if !src[want] {
			t.Fatalf("sources = %v, missing %s", src, want)
		}
	}
	hints := inboxPayloads(t, env.store, "judge_same_work")
	if len(hints) == 0 {
		t.Fatal("no hint")
	}
	for _, h := range hints {
		action, _ := h["action"].(string)
		if !strings.Contains(action, HintNoise) || !strings.Contains(action, "不阻擋") || h["suggested_by"] != "jev" || h["suggestion_only"] != true || h["probability_pct"] != float64(72) || !strings.HasPrefix(action, "🤖 Jev 建議") || !strings.Contains(action, "72%") {
			t.Fatalf("hint = %v", h)
		}
	}
	if got := inboxBotIDs(t, env.store, "judge_same_work"); len(got) == 0 || got[0] != "bot-parent" {
		t.Fatalf("hint bot ids = %v, want parent", got)
	}
	n := env.llm.count()
	if err := env.svc.CheckAssignment(ctx, listedCfg(true, true), env.deps, "new-557"); err != nil {
		t.Fatal(err)
	}
	if env.llm.count() != n {
		t.Fatal("the same pair was asked again")
	}
	if len(inboxPayloads(t, env.store, "judge_same_work")) != len(hints) {
		t.Fatal("the same pair hinted again")
	}
}

func inboxBotIDs(t *testing.T, store *db.CoreStore, kind string) []string {
	t.Helper()
	var out []string
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT bot_id FROM supervisor_inbox WHERE kind = ? ORDER BY rowid", kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var b *string
			if err := rows.Scan(&b); err != nil {
				return err
			}
			if b != nil {
				out = append(out, *b)
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func assignmentStatus(t *testing.T, store *db.CoreStore, id string) string {
	t.Helper()
	var st string
	if err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT status FROM supervisor_assignments WHERE id = ?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&st)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRunningTopLevelBotTitlesAndBranchesAreCandidatesOnlyInTheSameProject(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.8))
	seedProject(t, env.store, "other-project", "other-project")
	seedBot(t, env.store, "bot-caller", pTest, "caller", "claude", "", "")
	wt := filepath.Join(t.TempDir(), "top-level-wt")
	writeBranchFile(t, wt, "fix/lx1468")
	seedChildRun(t, env.store, "bot-active", pTest, "", "active-top-level", wt, "Top-level active title #1468")
	seedBot(t, env.store, "bot-idle", pTest, "idle-top-level", "claude", "", "")
	seedRun(t, env.store, "run-idle", "bot-idle", "stopped", "idle", "pane-idle", "Idle top-level title should stay out")
	seedBot(t, env.store, "bot-foreign", "other-project", "foreign-top-level", "claude", "", "")
	seedRun(t, env.store, "run-foreign", "bot-foreign", "running", "idle", "pane-foreign", "Foreign top-level title should stay out")
	issue := uint64(1468)
	ask := ClaimAsk{ProjectID: pTest, Caller: "bot-caller", Issue: &issue, Title: "Candidate issue #1468 title", Child: "caller"}
	if err := env.svc.CheckClaim(context.Background(), listedCfg(true, true), env.deps, ask); err != nil {
		t.Fatal(err)
	}
	blob := bodiesText(t, env.llm)
	for _, want := range []string{"Top-level active title #1468", "fix/lx1468"} {
		if !strings.Contains(blob, want) {
			t.Fatalf("missing candidate %q in %s", want, blob)
		}
	}
	for _, bad := range []string{"Idle top-level title should stay out", "Foreign top-level title should stay out"} {
		if strings.Contains(blob, bad) {
			t.Fatalf("unexpected candidate %q", bad)
		}
	}
	src := sourcesOf(t, sameRows(t, env.store))
	if !src["top_level_title"] || !src["top_level_branch"] {
		t.Fatalf("sources = %v", src)
	}
}

func TestHalfHintsAndJustUnderOnlyRecords(t *testing.T) {
	for _, tc := range []struct {
		p      float64
		hinted bool
	}{{0.5, true}, {0.49, false}} {
		env := newCollisionEnv(t, sameReply(tc.p))
		seedBot(t, env.store, "bot-a", pTest, "a", "claude", "", "")
		seedBot(t, env.store, "bot-b", pTest, "b", "claude", "", "")
		seedAssignment(t, env.store, "old", "bot-b", "修 sidebar 的捲動", "queued", 1)
		seedAssignment(t, env.store, "new", "bot-a", "修 sidebar 的捲動殘影", "queued", 1)
		if err := env.svc.CheckAssignment(context.Background(), listedCfg(true, true), env.deps, "new"); err != nil {
			t.Fatal(err)
		}
		if st := assignmentStatus(t, env.store, "new"); st != "queued" {
			t.Fatalf("p=%v status = %s", tc.p, st)
		}
		rows := sameRows(t, env.store)
		if len(rows) != 1 || rows[0].jev == nil || *rows[0].jev != tc.p {
			t.Fatalf("p=%v rows = %+v", tc.p, rows)
		}
		hints := len(inboxPayloads(t, env.store, "judge_same_work"))
		if tc.hinted && hints != 1 || !tc.hinted && hints != 0 {
			t.Fatalf("p=%v hints = %d", tc.p, hints)
		}
	}
}

func TestTimeoutAndHTTPFailureRecordAnErrorAndDoNotHintOrBlock(t *testing.T) {
	for _, cause := range []error{errors.New("request failed: timeout"), errors.New("http 500")} {
		env := newCollisionEnv(t, func(map[string]any) ([]byte, error) { return nil, cause })
		seedBot(t, env.store, "bot-a", pTest, "a", "claude", "", "")
		seedBot(t, env.store, "bot-b", pTest, "b", "claude", "", "")
		seedAssignment(t, env.store, "old", "bot-b", "修 quota 橫幅", "queued", 1)
		seedAssignment(t, env.store, "new", "bot-a", "修 quota 橫幅的誤判", "queued", 1)
		if err := env.svc.CheckAssignment(context.Background(), listedCfg(true, true), env.deps, "new"); err != nil {
			t.Fatal(err)
		}
		if st := assignmentStatus(t, env.store, "new"); st != "queued" {
			t.Fatalf("status = %s", st)
		}
		rows := sameRows(t, env.store)
		if len(rows) != 1 || rows[0].jev != nil || rows[0].err == nil || !strings.Contains(*rows[0].err, cause.Error()) {
			t.Fatalf("rows = %+v", rows)
		}
		if n := len(inboxPayloads(t, env.store, "judge_same_work")); n != 0 {
			t.Fatalf("failure hinted: %d", n)
		}
	}
}

func TestDisabledUnlistedMissingKeyAndNoticesSkipQuietly(t *testing.T) {
	setup := func(t *testing.T, env *collisionEnv, expects int64) {
		t.Helper()
		seedBot(t, env.store, "bot-a", pTest, "a", "claude", "", "")
		seedBot(t, env.store, "bot-b", pTest, "b", "claude", "", "")
		seedAssignment(t, env.store, "old", "bot-b", "做 A", "queued", 1)
		seedAssignment(t, env.store, "new", "bot-a", "做 A 的另一面", "queued", expects)
	}
	t.Run("disabled", func(t *testing.T) {
		env := newCollisionEnv(t, sameReply(0.99))
		setup(t, env, 1)
		if err := env.svc.CheckAssignment(context.Background(), listedCfg(false, true), env.deps, "new"); err != nil {
			t.Fatal(err)
		}
		if env.llm.count() != 0 || len(sameRows(t, env.store)) != 0 {
			t.Fatal("disabled judge asked or wrote")
		}
	})
	t.Run("unlisted", func(t *testing.T) {
		env := newCollisionEnv(t, sameReply(0.99))
		setup(t, env, 1)
		if err := env.svc.CheckAssignment(context.Background(), listedCfg(true, false), env.deps, "new"); err != nil {
			t.Fatal(err)
		}
		if env.llm.count() != 0 || len(sameRows(t, env.store)) != 0 {
			t.Fatal("unlisted project asked or wrote")
		}
	})
	t.Run("missing key", func(t *testing.T) {
		env := newCollisionEnv(t, sameReply(0.99))
		env.deps.keyReady = false
		setup(t, env, 1)
		if err := env.svc.CheckAssignment(context.Background(), listedCfg(true, true), env.deps, "new"); err != nil {
			t.Fatal(err)
		}
		if env.llm.count() != 0 || len(sameRows(t, env.store)) != 0 {
			t.Fatal("missing key wrote a ledger row")
		}
	})
	t.Run("notices", func(t *testing.T) {
		env := newCollisionEnv(t, sameReply(0.99))
		setup(t, env, 0)
		if err := env.svc.CheckAssignment(context.Background(), listedCfg(true, true), env.deps, "new"); err != nil {
			t.Fatal(err)
		}
		if env.llm.count() != 0 {
			t.Fatal("a notice was asked")
		}
	})
}

func TestALifecycleChangeWhileTheModelIsAnsweringSuppressesTheHintAndMarksTheRowStale(t *testing.T) {
	for _, tc := range []struct {
		to    string
		stale bool
	}{
		{"cancelled", true},
		{"awaiting_review", true},
		{"completed", true},
		{"superseded", true},
		{"blocked", true},
		{"delivered", false},
		{"quota_blocked", false},
	} {
		arrived := make(chan struct{}, 4)
		release := make(chan struct{})
		env := newCollisionEnv(t, func(body map[string]any) ([]byte, error) {
			arrived <- struct{}{}
			<-release
			return sameReply(0.93)(body)
		})
		seedBot(t, env.store, "bot-a", pTest, "a", "claude", "", "")
		seedBot(t, env.store, "bot-b", pTest, "b", "claude", "", "")
		seedAssignment(t, env.store, "old", "bot-b", "修 sidebar 的捲動", "queued", 1)
		seedAssignment(t, env.store, "new", "bot-a", "修 sidebar 的捲動殘影", "queued", 1)
		var wg sync.WaitGroup
		wg.Add(1)
		var checkErr error
		go func() {
			defer wg.Done()
			checkErr = env.svc.CheckAssignment(context.Background(), listedCfg(true, true), env.deps, "new")
		}()
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: model was never asked", tc.to)
		}
		setStatus(t, env.store, "new", tc.to)
		close(release)
		waitTimeout(t, tc.to, &wg)
		if checkErr != nil {
			t.Fatalf("%s: %v", tc.to, checkErr)
		}
		rows := sameRows(t, env.store)
		if len(rows) != 1 || rows[0].jev == nil || *rows[0].jev != 0.93 {
			t.Fatalf("%s: rows = %+v", tc.to, rows)
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(rows[0].matched), &line); err != nil {
			t.Fatal(err)
		}
		hints := len(inboxPayloads(t, env.store, "judge_same_work"))
		if tc.stale {
			if hints != 0 || line["stale"] != tc.to {
				t.Fatalf("%s: hints=%d stale=%v", tc.to, hints, line["stale"])
			}
		} else if hints != 1 || line["stale"] != nil {
			t.Fatalf("%s: hints=%d stale=%v", tc.to, hints, line["stale"])
		}
	}
}

func TestABurstAsksAtMostFifteenAndKeepsTheSharedIssue(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.2))
	seedBot(t, env.store, "bot-cand", pTest, "cand", "claude", "", "")
	for i := 0; i < 16; i++ {
		id := "bot-o" + string(rune('a'+i))
		seedBot(t, env.store, id, pTest, "o"+string(rune('a'+i)), "claude", "", "")
		seedAssignment(t, env.store, "old-"+string(rune('a'+i)), id, "unrelated padding fix number "+string(rune('a'+i))+" in web/src/pad"+string(rune('a'+i))+".tsx", "queued", 1)
	}
	seedBot(t, env.store, "bot-shared", pTest, "shared", "claude", "", "")
	seedAssignment(t, env.store, "old-shared", "bot-shared", "SHARED-557 跟 #557 是同一張票 daemon/src/judge.rs", "queued", 1)
	seedAssignment(t, env.store, "new", "bot-cand", "候選也是 #557，改 daemon/src/judge/collision.rs", "queued", 1)
	if err := env.svc.CheckAssignment(context.Background(), listedCfg(true, true), env.deps, "new"); err != nil {
		t.Fatal(err)
	}
	if n := env.llm.count(); n != MaxPairs {
		t.Fatalf("asks = %d, want %d", n, MaxPairs)
	}
	if !strings.Contains(bodiesText(t, env.llm), "SHARED-557") {
		t.Fatal("the shared-issue card was cut from the budget")
	}
	if assignmentStatus(t, env.store, "new") != "queued" || len(inboxPayloads(t, env.store, "judge_same_work")) != 0 {
		t.Fatal("0.2 hinted or changed status")
	}
}

func TestAClaimAtOrAboveHalfHintsOncePerPairAndNeverBlocks(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.72))
	parent := claimSetup(t, env, "卡住的畫面判斷 #1330")
	ask := claimAskFor(parent, "bot-newbie")
	if err := env.svc.CheckClaim(context.Background(), listedCfg(true, true), env.deps, ask); err != nil {
		t.Fatal(err)
	}
	rows := sameRows(t, env.store)
	if len(rows) != 1 || rows[0].jev == nil || *rows[0].jev != 0.72 {
		t.Fatalf("rows = %+v", rows)
	}
	if n := len(inboxPayloads(t, env.store, "judge_same_work")); n != 1 {
		t.Fatalf("hints = %d, want 1", n)
	}
	if err := env.svc.CheckClaim(context.Background(), listedCfg(true, true), env.deps, ask); err != nil {
		t.Fatal(err)
	}
	if env.llm.count() != 1 || len(sameRows(t, env.store)) != 1 {
		t.Fatal("the same pair was asked again")
	}
}

func TestAClaimBelowHalfOnlyLandsInTheLedger(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.3))
	parent := claimSetup(t, env, "卡住的畫面判斷 #1330")
	if err := env.svc.CheckClaim(context.Background(), listedCfg(true, true), env.deps, claimAskFor(parent, "bot-newbie")); err != nil {
		t.Fatal(err)
	}
	if n := len(sameRows(t, env.store)); n != 1 {
		t.Fatalf("ledger = %d, want 1", n)
	}
	if n := len(inboxPayloads(t, env.store, "judge_same_work")); n != 0 {
		t.Fatalf("below half hinted: %d", n)
	}
}

func TestAClaimAsksNothingWhenTheModelIsOffOrTheProjectIsNotListed(t *testing.T) {
	for _, tc := range []struct{ enabled, listed bool }{{false, true}, {true, false}} {
		env := newCollisionEnv(t, sameReply(0.9))
		parent := claimSetup(t, env, "卡住的畫面判斷 #1330")
		if err := env.svc.CheckClaim(context.Background(), listedCfg(tc.enabled, tc.listed), env.deps, claimAskFor(parent, "bot-newbie")); err != nil {
			t.Fatal(err)
		}
		if env.llm.count() != 0 || len(sameRows(t, env.store)) != 0 {
			t.Fatalf("enabled=%v listed=%v asked or wrote", tc.enabled, tc.listed)
		}
	}
}

func TestAClaimNeverComparesTheChildWithItsOwnRunningWork(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.9))
	parent := claimSetup(t, env, "別的工作 #77")
	seedRun(t, env.store, "run-newbie", "bot-newbie", "running", "idle", "pane-newbie", "修卡住的畫面判斷 自己的 SELF-1330")
	seedAssignment(t, env.store, "own-1330", "bot-newbie", "SELF-ASSIGNMENT 還沒驗收", "queued", 1)
	if err := env.svc.CheckClaim(context.Background(), listedCfg(true, true), env.deps, claimAskFor(parent, "bot-newbie")); err != nil {
		t.Fatal(err)
	}
	if env.llm.count() != 1 {
		t.Fatalf("asks = %d, want 1 (only sib)", env.llm.count())
	}
	if text := bodiesText(t, env.llm); strings.Contains(text, "SELF-1330") || strings.Contains(text, "SELF-ASSIGNMENT") {
		t.Fatalf("child's own work compared: %s", text)
	}
}

func TestAClaimWhoseChildIsNotABotHereIsRecordedUnderTheCaller(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.9))
	parent := claimSetup(t, env, "卡住的畫面判斷 #1330")
	if err := env.svc.CheckClaim(context.Background(), listedCfg(true, true), env.deps, claimAskFor(parent, "ghost-child-id")); err != nil {
		t.Fatal(err)
	}
	rows := sameRows(t, env.store)
	if len(rows) == 0 || rows[0].botID != parent {
		t.Fatalf("rows = %+v, want bot %s", rows, parent)
	}
	if env.llm.count() != 1 {
		t.Fatalf("asks = %d, want 1", env.llm.count())
	}
}

func TestAClaimFindsItsChildByBotIDNeverByName(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.9))
	parent := claimSetup(t, env, "別的工作 #77")
	seedRun(t, env.store, "run-newbie", "bot-newbie", "running", "idle", "pane-newbie", "修卡住的畫面判斷 自己的 SELF-1330")
	mustExec(t, env.store, "UPDATE bots SET name = 'renamed-newbie' WHERE id = ?", "bot-newbie")
	if err := env.svc.CheckClaim(context.Background(), listedCfg(true, true), env.deps, claimAskFor(parent, "bot-newbie")); err != nil {
		t.Fatal(err)
	}
	if text := bodiesText(t, env.llm); strings.Contains(text, "SELF-1330") {
		t.Fatalf("child found by ID still compared its own card: %s", text)
	}
	if rows := sameRows(t, env.store); len(rows) == 0 || rows[0].botID != "bot-newbie" {
		t.Fatalf("rows = %+v, want child bot", rows)
	}

	seedBot(t, env.store, "bot-impostor", pTest, "newbie", "claude", "", "")
	seedRun(t, env.store, "run-impostor", "bot-impostor", "running", "idle", "pane-impostor", "修卡住的畫面判斷 同名者 NAMESAKE-1330")
	ask := claimAskFor(parent, "")
	ask.ClaimID = "claim-by-name-only"
	if err := env.svc.CheckClaim(context.Background(), listedCfg(true, true), env.deps, ask); err != nil {
		t.Fatal(err)
	}
	if text := bodiesText(t, env.llm); !strings.Contains(text, "NAMESAKE-1330") {
		t.Fatalf("namesake's card missing: %s", text)
	}
	var ids []string
	if err := env.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT bot_id FROM judge_shadow WHERE regex_verdict = 'same_work' AND run_id LIKE 'claim:claim-by-name-only%'")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var b string
			if err := rows.Scan(&b); err != nil {
				return err
			}
			ids = append(ids, b)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(ids) == 0 {
		t.Fatal("no by-name claim rows")
	}
	for _, b := range ids {
		if b != parent {
			t.Fatalf("by-name claim recorded under %s, want caller %s", b, parent)
		}
	}
}

func TestAHandedOffProjectIsNotAskedAboutAClaim(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.9))
	parent := claimSetup(t, env, "卡住的畫面判斷 #1330")
	mustExec(t, env.store, "UPDATE projects SET handed_off_to = 'remote' WHERE id = ?", pTest)
	if err := env.svc.CheckClaim(context.Background(), listedCfg(true, true), env.deps, claimAskFor(parent, "bot-newbie")); err != nil {
		t.Fatal(err)
	}
	if env.llm.count() != 0 || len(sameRows(t, env.store)) != 0 || len(inboxPayloads(t, env.store, "judge_same_work")) != 0 {
		t.Fatal("handed-off project asked, wrote or notified")
	}
}

func TestAHandedOffProjectIsNotAskedAboutAnAssignment(t *testing.T) {
	env := newCollisionEnv(t, sameReply(0.9))
	seedBot(t, env.store, "bot-a", pTest, "a", "claude", "", "")
	seedBot(t, env.store, "bot-b", pTest, "b", "claude", "", "")
	seedAssignment(t, env.store, "old", "bot-b", "修 sidebar 的捲動", "queued", 1)
	seedAssignment(t, env.store, "new", "bot-a", "修 sidebar 的捲動殘影", "queued", 1)
	mustExec(t, env.store, "UPDATE projects SET handed_off_to = 'remote' WHERE id = ?", pTest)
	if err := env.svc.CheckAssignment(context.Background(), listedCfg(true, true), env.deps, "new"); err != nil {
		t.Fatal(err)
	}
	if env.llm.count() != 0 || len(sameRows(t, env.store)) != 0 || len(inboxPayloads(t, env.store, "judge_same_work")) != 0 {
		t.Fatal("handed-off project asked, wrote or notified")
	}
	if assignmentStatus(t, env.store, "new") != "queued" {
		t.Fatal("status moved")
	}
}

func TestRankPutsTheCardThatSharesTheCandidatesIssueRefFirst(t *testing.T) {
	mk := func(key, issueRef string) card {
		return card{key: key, source: "candidate", jevKind: "work somebody is about to start", title: "修卡住的畫面判斷", summary: "修卡住的畫面判斷", issueRef: issueRef}
	}
	others := func() []card {
		var v []card
		for i := 0; i < 16; i++ {
			v = append(v, mk(fmtKey(i), ""))
		}
		return append(v, mk("zzz-shared", "#77"))
	}
	ranked := rank(mk("claim:x:77", "#77"), others())
	if len(ranked) != MaxPairs {
		t.Fatalf("len = %d, want %d", len(ranked), MaxPairs)
	}
	if ranked[0].key != "zzz-shared" {
		t.Fatalf("first = %s, want zzz-shared", ranked[0].key)
	}
	for _, c := range rank(mk("claim:x:77", ""), others()) {
		if c.key == "zzz-shared" {
			t.Fatal("without an issue ref the shared card should be cut by the key order")
		}
	}
}

func fmtKey(i int) string {
	return "asg:0" + string(rune('a'+i))
}
