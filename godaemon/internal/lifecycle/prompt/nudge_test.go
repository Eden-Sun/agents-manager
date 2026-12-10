package prompt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func jl(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func toolUse() string {
	return jl(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "toolu_1", "name": "Bash", "input": map[string]any{"command": "cargo test"}}}}})
}

func toolResult() string {
	return jl(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "Exit code 137", "is_error": true}}}})
}

func reply(text string) string {
	return jl(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}}}})
}

func user(text string) string {
	return jl(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
}

func logOf(lines ...string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	return out
}

func killed() string { return logOf(user("跑測試"), toolUse()) }

func TestOnlyABusyClaudeResumeIsNudged(t *testing.T) {
	s := func(v string) *string { return &v }
	eq(t, WantsNudge("claude", true, s("working")), true)
	eq(t, WantsNudge("claude", true, s("blocked")), false)
	eq(t, WantsNudge("claude", true, s("turn_in_flight")), true)
	eq(t, WantsNudge("claude", true, nil), false)
	eq(t, WantsNudge("claude", false, s("working")), false)
	eq(t, WantsNudge("codex", true, s("working")), false)
	eq(t, WantsNudge("grok", true, s("working")), false)
}

func TestOnlyAKilledToolAtTheTailCounts(t *testing.T) {
	system := jl(map[string]any{"type": "system", "subtype": "stop_hook_summary"})
	meta := jl(map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"role": "user", "content": "<local-command-caveat>"}})
	thinking := jl(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "thinking", "thinking": "…"}}}})
	interrupted := jl(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "[Request interrupted by user for tool use]"}}}})
	unknown := jl(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1",
		"content": "[Tool call interrupted: the session ended before this call's result was recorded, so its outcome is unknown. Check whether it took effect before relying on it or running it again.]"}}}})
	for _, c := range []struct {
		name  string
		lines []string
		want  bool
	}{
		{"tool_use 沒有結果", []string{user("跑"), reply("我先跑測試"), toolUse()}, true},
		{"tool_result 之後沒回覆", []string{user("跑"), toolUse(), toolResult()}, true},
		{"接回補的 outcome unknown", []string{user("跑"), toolUse(), unknown}, true},
		{"後面只有系統列與 meta", []string{user("跑"), toolUse(), system, meta}, true},
		{"tool_result 後只想了一下", []string{user("跑"), toolUse(), toolResult(), thinking}, true},
		{"讀尾巴切到一半的第一行", []string{`ol_use"}]}}`, toolUse()}, true},
		{"正常回覆", []string{user("跑"), toolUse(), toolResult(), reply("測試都過了")}, false},
		{"回覆後面接系統列", []string{user("跑"), reply("好了"), system}, false},
		{"使用者中斷", []string{user("跑"), toolUse(), toolResult(), interrupted}, false},
		{"使用者打了字還沒回", []string{reply("好了"), user("下一件")}, false},
		{"空檔", nil, false},
		{"只有 meta", []string{meta}, false},
	} {
		eq(t, EndsMidTool(logOf(c.lines...)), c.want, c.name)
	}
}

func TestEndsMidToolRejectsTrailingGarbageLikeSerde(t *testing.T) {
	eq(t, EndsMidTool(toolUse()+" x\n"), false)
	eq(t, EndsMidTool(toolUse()+"\r\n"), true)
}

func TestAccountTranscriptUsesTheRecordedCwdDirectory(t *testing.T) {
	p, ok := AccountTranscript("/acct", "/old/projects/-Users-me-x/sid.jsonl", "sid-2")
	eq(t, ok, true)
	eq(t, p, "/acct/projects/-Users-me-x/sid-2.jsonl")
	for _, bad := range []string{"sid.jsonl", "/sid.jsonl", "", "../sid.jsonl"} {
		_, ok := AccountTranscript("/acct", bad, "s")
		eq(t, ok, false, bad)
	}
}

type fakeGrace struct {
	mu    sync.Mutex
	holds map[ports.BotID]time.Time
}

func (g *fakeGrace) HoldOf(bot ports.BotID) (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	at, ok := g.holds[bot]
	return at, ok
}

type fakeNudgeServices struct {
	t       *testing.T
	store   *db.CoreStore
	configs map[string]string
	flushed []ports.BotID
}

func (f *fakeNudgeServices) IdentityConfigDir(_ context.Context, _ string, identity *string) (string, error) {
	d, ok := f.configs[str(identity)]
	if !ok {
		return "", errors.New("no such identity")
	}
	return d, nil
}

func (f *fakeNudgeServices) QueueNudge(ctx context.Context, conv, bot, text, crid, from string) (string, error) {
	id := db.NewULID()
	err := f.store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, queue_class, created_at, prompt_text) VALUES (?,?,'web','queued','pending',?,'daemon',?,?)", id, conv, crid, db.Now(), text); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, created_at) VALUES (?,?,?,'user',?,'web',?,?)", db.NewULID(), conv, id, text, from, db.Now())
		return err
	})
	return id, err
}

func (f *fakeNudgeServices) ScheduleQueueFlush(bot ports.BotID) { f.flushed = append(f.flushed, bot) }

type fakeRevoker struct {
	revoked []string
	whys    []string
}

func (r *fakeRevoker) RevokeQueuedTurn(_ context.Context, turn ports.TurnID, why string) (bool, error) {
	r.revoked = append(r.revoked, string(turn))
	r.whys = append(r.whys, why)
	return true, nil
}

type nudgeEnv struct {
	store   *db.CoreStore
	n       *Nudger
	grace   *fakeGrace
	svc     *fakeNudgeServices
	revoker *fakeRevoker
	dir     string
}

const cwdKey = "-Users-me-project-x"

func writeTranscript(t *testing.T, configDir, body string) string {
	t.Helper()
	dir := filepath.Join(configDir, "projects", cwdKey)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "sid-b.jsonl")
	if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func newNudgeEnv(t *testing.T) *nudgeEnv {
	t.Helper()
	store := newStore(t, "UPDATE bots SET identity='cc' WHERE id='b';")
	dir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	svc := &fakeNudgeServices{t: t, store: store, configs: map[string]string{"cc": filepath.Join(dir, "cc")}}
	grace := &fakeGrace{holds: map[ports.BotID]time.Time{}}
	rev := &fakeRevoker{}
	n, err := NewNudger(NudgeDeps{Store: store, Clock: &autoClock{}, Locks: noLocks{}, Tasks: noTasks{}, Files: localfs.New(), Grace: grace, Services: svc, Revoker: rev, Manual: true})
	if err != nil {
		t.Fatal(err)
	}
	return &nudgeEnv{store: store, n: n, grace: grace, svc: svc, revoker: rev, dir: dir}
}

type noLocks struct{}

func (noLocks) PortMode() ports.Mode { return ports.ModeReplay }
func (noLocks) LockBot(context.Context, ports.BotID) (ports.BotLockGuard, error) {
	return nil, errors.New("unused")
}
func (noLocks) TryLockBot(ports.BotID) (ports.BotLockGuard, bool) { return nil, false }
func (noLocks) LockBotsInOrder(context.Context, []ports.BotID) (ports.BotLockSet, error) {
	return nil, errors.New("unused")
}

type noTasks struct{}

func (noTasks) PortMode() ports.Mode                              { return ports.ModeReplay }
func (noTasks) Go(context.Context, string, func(context.Context)) {}
func (noTasks) Wait()                                             {}

func (e *nudgeEnv) resumable(t *testing.T, id, state, status, startedAt string, turnError *string, body string) {
	t.Helper()
	path := writeTranscript(t, filepath.Join(e.dir, "cc"), body)
	exec(t, e.store, "INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at, ended_at, turn_error) VALUES (?,?,?,?,'sid-b',?,?,'2026-09-24T00:01:00Z',?)",
		id, "b", state, status, path, startedAt, turnError)
}

func (e *nudgeEnv) newRun(t *testing.T, id string) {
	t.Helper()
	exec(t, e.store, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, native_session_id, resume_session_id, started_at) VALUES (?,'b','starting','unknown','pane','sid-b','sid-b','2026-09-24T01:00:00.000Z')", id)
}

func (e *nudgeEnv) settle(t *testing.T, run string, outcome *string) {
	t.Helper()
	exec(t, e.store, "UPDATE runs SET state='running', agent_status='idle', resume_session_id=NULL, resume_outcome=?, native_session_id='sid-b' WHERE id=?", outcome, run)
}

func (e *nudgeEnv) queued(t *testing.T) []string {
	t.Helper()
	var out []string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT m.content || '|' || COALESCE(m.relay_from,'') FROM turns t JOIN messages m ON m.turn_id = t.id WHERE t.conversation_id = 'c' AND t.status = 'queued' ORDER BY t.created_at, t.rowid")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func (e *nudgeEnv) bot(t *testing.T) db.Bot { return fetchBot(t, e.store, "b") }

func (e *nudgeEnv) armStart(t *testing.T, run string) {
	t.Helper()
	busy := e.n.PriorRunEndedBusy(context.Background(), e.bot(t), true)
	e.newRun(t, run)
	if busy != nil {
		e.n.Arm(context.Background(), e.bot(t), run, *busy)
	}
}

func (e *nudgeEnv) armed(t *testing.T) string {
	r, _ := e.n.ArmedRun("b")
	return r
}

func at(d time.Duration) ports.MonoTime { return ports.MonoTime(d) }

func ptr(s string) *string { return &s }

func TestAClaudeRestartedWhileBusyIsArmedWithoutTakingTheQueue(t *testing.T) {
	for _, c := range []struct {
		status string
		want   bool
	}{{"working", true}, {"blocked", false}, {"idle", false}} {
		e := newNudgeEnv(t)
		e.resumable(t, "old", "running", c.status, "2026-09-24T00:00:00Z", nil, killed())
		busy := e.n.BusyBeforeRestart(context.Background(), e.bot(t), true)
		exec(t, e.store, "UPDATE runs SET state='stopped' WHERE id='old'")
		e.newRun(t, "new")
		if busy != nil {
			e.n.Arm(context.Background(), e.bot(t), "new", *busy)
		}
		eq(t, len(e.queued(t)), 0, c.status)
		eq(t, e.armed(t) == "new", c.want, c.status)
	}
}

func TestAnOpenTurnCountsAsBusy(t *testing.T) {
	e := newNudgeEnv(t)
	e.resumable(t, "old", "running", "idle", "2026-09-24T00:00:00Z", nil, killed())
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t','c','old','web','in_flight','ok','t')")
	busy := e.n.BusyBeforeRestart(context.Background(), e.bot(t), true)
	eq(t, str(busy), "turn_in_flight")
}

func TestAStartAfterThePaneDiedMidWorkIsArmed(t *testing.T) {
	for _, c := range []struct {
		state, status string
		want          bool
	}{{"exited", "working", true}, {"exited", "blocked", false}, {"exited", "idle", false}, {"stopped", "working", false}} {
		e := newNudgeEnv(t)
		e.resumable(t, "old", c.state, c.status, "2026-09-24T00:00:00Z", nil, killed())
		e.armStart(t, "new")
		eq(t, e.armed(t) == "new", c.want, c.state+"/"+c.status)
		eq(t, len(e.queued(t)), 0)
	}
}

func TestARunCutShortByAnAPIErrorIsNotNudged(t *testing.T) {
	e := newNudgeEnv(t)
	e.resumable(t, "old", "exited", "working", "2026-09-24T00:00:00Z", ptr("API Error: 429 rate limit"), killed())
	e.armStart(t, "new")
	eq(t, e.armed(t), "", "啟動：上一個 run 撞額度收掉的不補")

	e = newNudgeEnv(t)
	e.resumable(t, "old", "running", "working", "2026-09-24T00:00:00Z", ptr("API Error: 429 rate limit"), killed())
	eq(t, e.n.BusyBeforeRestart(context.Background(), e.bot(t), true) == nil, true, "重啟：這一回合撞額度收掉的不補")
}

func TestARunTheUserInterruptedIsNotNudged(t *testing.T) {
	e := newNudgeEnv(t)
	e.resumable(t, "old", "running", "working", "2026-09-24T00:00:00Z", nil, killed())
	e.grace.holds["b"] = time.Date(2026, 9, 24, 0, 0, 30, 0, time.UTC)
	eq(t, e.n.BusyBeforeRestart(context.Background(), e.bot(t), true) == nil, true)
	e.grace.holds["b"] = time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	eq(t, str(e.n.BusyBeforeRestart(context.Background(), e.bot(t), true)), "working", "比這個 run 早的中斷不算")
}

func TestThePreviousRunIsTheLastOneWrittenNotTheLargestTimestampString(t *testing.T) {
	e := newNudgeEnv(t)
	e.resumable(t, "r1", "exited", "working", "2026-09-24T00:00:00Z", nil, killed())
	e.resumable(t, "r2", "stopped", "idle", "2026-09-24T00:00:00.500Z", nil, killed())
	e.armStart(t, "new")
	eq(t, e.armed(t), "")
}

func TestTheNudgeNeedsAKilledToolAVerifiedResumeAndAnEmptyQueue(t *testing.T) {
	tails := []struct {
		name   string
		body   string
		killed bool
	}{
		{"tool_use", killed(), true},
		{"tool_result", logOf(user("跑"), toolUse(), toolResult()), true},
		{"reply", logOf(user("跑"), toolUse(), toolResult(), reply("做完了")), false},
		{"empty", "", false},
	}
	for _, tail := range tails {
		for _, verified := range []bool{true, false} {
			for _, queueInWindow := range []bool{false, true} {
				name := tail.name
				e := newNudgeEnv(t)
				e.resumable(t, "old", "exited", "working", "2026-09-24T00:00:00Z", nil, tail.body)
				e.armStart(t, "new")
				eq(t, e.armed(t), "new", name)
				outcome := "mismatch"
				if verified {
					outcome = "verified"
				}
				e.settle(t, "new", &outcome)
				eq(t, e.n.CheckAt(context.Background(), "b", at(0)), false, name)
				if queueInWindow {
					exec(t, e.store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, queue_class, created_at, prompt_text) VALUES ('agm','c','web','queued','pending','agm-1','relay','t','派工')")
					exec(t, e.store, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, created_at) VALUES ('m-agm','c','agm','user','派工','web','agm','t')")
				}
				sent := e.n.CheckAt(context.Background(), "b", at(NudgeIdleWait))
				want := tail.killed && verified && !queueInWindow
				eq(t, sent, want, name, verified, queueInWindow)
				var expect []string
				if queueInWindow {
					expect = append(expect, "派工|agm")
				}
				if want {
					expect = append(expect, NudgeText+"|daemon")
				}
				got := e.queued(t)
				eq(t, len(got), len(expect), name)
				for i := range got {
					eq(t, got[i], expect[i])
				}
				eq(t, e.armed(t), "", "不論送不送，這個 run 都不再看")
				eq(t, e.n.CheckAt(context.Background(), "b", at(3*NudgeIdleWait)), false, "同一個 run 只補一次")
			}
		}
	}
}

func TestTheTenSecondsStartOnceTheResumeIsVerifiedAndIdle(t *testing.T) {
	e := newNudgeEnv(t)
	e.resumable(t, "old", "exited", "working", "2026-09-24T00:00:00Z", nil, killed())
	e.armStart(t, "new")
	exec(t, e.store, "UPDATE runs SET state='running', agent_status='idle' WHERE id='new'")
	eq(t, e.n.CheckAt(context.Background(), "b", at(0)), false)
	eq(t, e.n.CheckAt(context.Background(), "b", at(2*NudgeIdleWait)), false, "還沒結論就不開始算")
	e.settle(t, "new", ptr("verified"))
	t1 := 3 * NudgeIdleWait
	eq(t, e.n.CheckAt(context.Background(), "b", at(t1)), false)
	eq(t, e.n.CheckAt(context.Background(), "b", at(t1+NudgeIdleWait-time.Second)), false, "9 秒：還不送")
	eq(t, len(e.queued(t)), 0)
	eq(t, e.n.CheckAt(context.Background(), "b", at(t1+NudgeIdleWait)), true)
	got := e.queued(t)
	eq(t, len(got), 1)
	eq(t, got[0], NudgeText+"|daemon")
	eq(t, len(e.svc.flushed), 1)
}

func TestActivityDuringTheWindowCancelsTheNudge(t *testing.T) {
	for _, c := range []string{"working", "blocked", "turn"} {
		e := newNudgeEnv(t)
		e.resumable(t, "old", "exited", "working", "2026-09-24T00:00:00Z", nil, killed())
		e.armStart(t, "new")
		e.settle(t, "new", ptr("verified"))
		eq(t, e.n.CheckAt(context.Background(), "b", at(0)), false)
		if c == "turn" {
			exec(t, e.store, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('t','c','new','web','completed','ok','t')")
		} else {
			exec(t, e.store, "UPDATE runs SET agent_status=? WHERE id='new'", c)
			eq(t, e.n.CheckAt(context.Background(), "b", at(3*time.Second)), false)
			exec(t, e.store, "UPDATE runs SET agent_status='idle' WHERE id='new'")
		}
		eq(t, e.n.CheckAt(context.Background(), "b", at(NudgeIdleWait)), false, c)
		eq(t, len(e.queued(t)), 0, c)
	}
}

func TestTheTranscriptIsReadFromTheAccountsConfigDir(t *testing.T) {
	for _, c := range []struct {
		name, old, account string
		want               bool
	}{
		{"帳號那份是被砍的工具", logOf(user("跑"), reply("好了")), killed(), true},
		{"帳號那份已經回覆了", killed(), logOf(user("跑"), toolUse(), toolResult(), reply("好了")), false},
	} {
		e := newNudgeEnv(t)
		old := writeTranscript(t, filepath.Join(e.dir, "old"), c.old)
		exec(t, e.store, "INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at, ended_at) VALUES ('old','b','exited','working','sid-b',?,'2026-09-24T00:00:00Z','2026-09-24T00:01:00Z')", old)
		e.svc.configs["cc-new"] = filepath.Join(e.dir, "cc-new")
		exec(t, e.store, "UPDATE bots SET identity='cc-new' WHERE id='b'")
		e.armStart(t, "new")
		writeTranscript(t, filepath.Join(e.dir, "cc-new"), c.account)
		e.settle(t, "new", ptr("verified"))
		eq(t, e.n.CheckAt(context.Background(), "b", at(0)), false)
		eq(t, e.n.CheckAt(context.Background(), "b", at(NudgeIdleWait)), c.want, c.name)
	}
}

func TestAQueuedNudgeIsWithdrawnUnlessTheResumeIsStillVerified(t *testing.T) {
	for _, c := range []struct {
		outcome   *string
		forRun    string
		withdrawn bool
		why       string
	}{
		{ptr("verified"), "new", false, ""},
		{ptr("mismatch"), "new", true, withdrawMismatch},
		{ptr("unverified"), "new", true, withdrawUnverif},
		{nil, "new", true, withdrawNoHook},
		{ptr("verified"), "older", true, withdrawGoneRun},
	} {
		e := newNudgeEnv(t)
		run := db.Run{ID: "new", BotID: "b", ResumeOutcome: c.outcome}
		turn := db.Turn{ID: "q", ClientRequestID: ptr(NudgeCRIDPrefix + c.forRun)}
		done, err := e.n.WithdrawUnlessResumed(context.Background(), turn, run)
		eq(t, err == nil && done == c.withdrawn, true, str(c.outcome), c.forRun)
		if c.withdrawn {
			eq(t, e.revoker.whys[0], c.why)
		} else {
			eq(t, len(e.revoker.revoked), 0)
		}
	}
	e := newNudgeEnv(t)
	done, err := e.n.WithdrawUnlessResumed(context.Background(), db.Turn{ID: "x", ClientRequestID: ptr("agm-1")}, db.Run{ID: "new"})
	eq(t, done || err != nil, false, "不是續行提示的一律放行")
}

func TestAFallbackToANewConversationIsNotNudged(t *testing.T) {
	e := newNudgeEnv(t)
	exec(t, e.store, "INSERT INTO runs (id, bot_id, state, agent_status, started_at, ended_at) VALUES ('old','b','exited','working','2026-09-24T00:00:00Z','2026-09-24T00:01:00Z')")
	exec(t, e.store, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('new','b','running','idle','2026-09-24T01:00:00Z')")
	e.n.Arm(context.Background(), e.bot(t), "new", "working")
	eq(t, e.armed(t), "")
	eq(t, len(e.queued(t)), 0)
}

func TestAnAlreadyQueuedPromptIsLeftAlone(t *testing.T) {
	e := newNudgeEnv(t)
	e.resumable(t, "old", "exited", "working", "2026-09-24T00:00:00Z", nil, killed())
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, origin, status, delivery, client_request_id, queue_class, created_at, prompt_text) VALUES ('agm','c','web','queued','pending','agm-1','relay','t','派工')")
	exec(t, e.store, "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, relay_from, created_at) VALUES ('m-agm','c','agm','user','派工','web','agm','t')")
	e.armStart(t, "new")
	e.settle(t, "new", ptr("verified"))
	eq(t, e.n.CheckAt(context.Background(), "b", at(0)), false)
	eq(t, e.armed(t), "")
	got := e.queued(t)
	eq(t, len(got), 1)
	eq(t, got[0], "派工|agm")
}

func TestADeletedBotsResumeNudgeCandidateIsDropped(t *testing.T) {
	e := newNudgeEnv(t)
	e.n.armed["nudge-gone"] = &armed{runID: "r"}
	e.n.armed["nudge-kept"] = &armed{runID: "r"}
	e.n.RetainBots([]string{"nudge-kept"})
	_, gone := e.n.ArmedRun("nudge-gone")
	_, kept := e.n.ArmedRun("nudge-kept")
	eq(t, !gone && kept, true)
}

func TestARemoteBotsTranscriptIsNotRead(t *testing.T) {
	e := newNudgeEnv(t)
	e.resumable(t, "old", "exited", "working", "2026-09-24T00:00:00Z", nil, killed())
	exec(t, e.store, "UPDATE projects SET host='m4p' WHERE id='p'")
	e.armStart(t, "new")
	e.settle(t, "new", ptr("verified"))
	eq(t, e.n.CheckAt(context.Background(), "b", at(0)), false)
	eq(t, e.n.CheckAt(context.Background(), "b", at(NudgeIdleWait)), false)
	eq(t, len(e.queued(t)), 0)
}

func TestNudgeSQLMatchesTheRustSource(t *testing.T) {
	src := rustSource(t, rustDir+"resume_nudge.rs")
	for _, q := range []string{priorRunSQL, resumedRunSQL, nudgeCountsSQL, recordedPathSQL, withdrawGoneRun, withdrawMismatch, withdrawUnverif, withdrawNoHook, NudgeCRIDPrefix} {
		requireSQL(t, src, q)
	}
	requireSQL(t, src, "[來自 AG Man daemon] 重啟前你正在進行的工作被中斷了（重啟當下可能有工具還在跑，結果不明）。\\\n請先確認上一個工具的實際結果，再接著把原本的工作做完。")
}

func TestNewNudgerRefusesNilDeps(t *testing.T) {
	_, err := NewNudger(NudgeDeps{})
	eq(t, errors.Is(err, ErrMissingDeps), true)
}
