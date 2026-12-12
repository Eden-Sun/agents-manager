package core

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pendingquestion"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	pqSession   = "01a15bc3-38d3-78d2-8277-ce884f555ebc"
	pqCollapsed = "• Queued follow-up inputs\n  ? 1 question · 7s\n    shift+← to answer\n› Ask Codex to do anything\n"
	pqPane      = "pane-async-api"
)

type pqLocal struct {
	mu      sync.Mutex
	allowed bool
	logs    map[string]string
	checked []string
	reads   []string
}

func (f *pqLocal) LocalTranscriptAllowed(_ context.Context, bot db.Bot, path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checked = append(f.checked, bot.ID+":"+path)
	return f.allowed
}

func (f *pqLocal) ReadLocalTail(_ context.Context, path string, max int64) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, fmt.Sprintf("%s:%d", path, max))
	s, ok := f.logs[path]
	return s, ok
}

type pqRemote struct {
	log   string
	ok    bool
	fresh bool
	calls []string
}

func (f *pqRemote) PendingTail(_ context.Context, bot db.Bot, run db.Run, host string) (string, bool, bool) {
	f.calls = append(f.calls, bot.ID+":"+run.ID+":"+host)
	return f.log, f.ok, f.fresh
}

type pqJev struct {
	hint  map[string]any
	calls []string
}

func (f *pqJev) HintFor(_ context.Context, bot db.Bot, runID, toolUseID string, input map[string]any, fresh bool) map[string]any {
	raw, _ := serdejson.MarshalSortedString(input)
	f.calls = append(f.calls, fmt.Sprintf("%s:%s:%s:%v:%s", bot.ID, runID, toolUseID, fresh, raw))
	return f.hint
}

type pqSessions struct {
	mu   sync.Mutex
	live map[string]string
}

func (f *pqSessions) LiveSession(_ context.Context, _ db.Run, pane string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.live[pane]
	return s, ok
}

type pqRollouts struct {
	local    map[string]string
	remote   string
	onRemote func()
	remotes  int
}

func (f *pqRollouts) LocalTail(_ context.Context, _ db.Bot, session string) (string, bool) {
	s, ok := f.local[session]
	return s, ok
}

func (f *pqRollouts) RemotePending(context.Context, db.Bot, db.Run, string, string) ([]codexasync.AsyncQuestion, bool) {
	f.remotes++
	if f.onRemote != nil {
		f.onRemote()
	}
	return codexasync.PendingAsyncQuestions(f.remote), true
}

type pqRig struct {
	*env
	local    *pqLocal
	remote   *pqRemote
	jev      *pqJev
	panes    *portstest.FakeRunPaneReader
	sessions *pqSessions
	rollouts *pqRollouts
}

func newPQ(t *testing.T) *pqRig {
	t.Helper()
	e := newEnv(t)
	g := &pqRig{env: e, local: &pqLocal{logs: map[string]string{}}, remote: &pqRemote{}, jev: &pqJev{},
		panes: portstest.NewFakeRunPaneReader(), sessions: &pqSessions{live: map[string]string{}}, rollouts: &pqRollouts{local: map[string]string{}}}
	obs, err := codexasync.New(context.Background(), codexasync.Deps{Store: e.store, Panes: g.panes, Sessions: g.sessions, Rollouts: g.rollouts,
		Tasks: &portstest.FakeBgTasks{}, EmitBotStatus: func(context.Context, string) {}})
	if err != nil {
		t.Fatal(err)
	}
	rt := runtime.Load()
	rt.PendingLocal, rt.PendingRemote, rt.CodexAsync, rt.Jev = g.local, g.remote, obs, g.jev
	return g
}

func (g *pqRig) get(t *testing.T, bot string) map[string]any {
	t.Helper()
	w := g.do(http.MethodGet, "/api/bots/"+bot+"/pending-question", "", asUser)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	v, err := serdejson.DecodeAny(w.Body.String())
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func (g *pqRig) claudeRun(t *testing.T, transcript any) {
	t.Helper()
	g.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at, transcript_path) VALUES ('rb','b','running','blocked','pane-b','b','t',?)", transcript)
}

func (g *pqRig) codexRun(t *testing.T, dbSession string) {
	t.Helper()
	g.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at, native_session_id, herdr_session) VALUES ('rcx','cx','running','blocked',?,'cx','t',?,'test')", pqPane, dbSession)
}

func (g *pqRig) codex(t *testing.T, files map[string][]string, screen string, live *string, dbSession string) {
	t.Helper()
	for s, lines := range files {
		g.rollouts.local[s] = strings.Join(lines, "\n")
	}
	g.panes.SetPlain(pqPane, screen)
	if live != nil {
		g.sessions.live[pqPane] = *live
	}
	g.codexRun(t, dbSession)
}

func (g *pqRig) codexLive(t *testing.T, rollout []string, screen string) {
	t.Helper()
	live := pqSession
	g.codex(t, map[string][]string{pqSession: rollout}, screen, &live, pqSession)
}

func pqAsk(callID string, questions string) string {
	args, _ := serdejson.MarshalString(map[string]any{"questions": mustAny(questions)})
	raw, _ := serdejson.MarshalString(map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call", "name": "request_user_input_async", "call_id": callID, "arguments": args}})
	return raw
}

func pqReply(callID string, index int) string {
	item, _ := serdejson.MarshalString([]any{"request_user_input_async", callID, index})
	items, _ := serdejson.MarshalString([]any{map[string]any{"answer": "x", "question": "q", "questionItemId": item}})
	raw, _ := serdejson.MarshalString(map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user",
		"content": []any{map[string]any{"type": "input_text", "text": "<send_user_message_question_reply>\n" + items + "\n</send_user_message_question_reply>"}}}})
	return raw
}

func mustAny(s string) any {
	v, err := serdejson.DecodeAny(s)
	if err != nil {
		panic(err)
	}
	return v
}

func pqJSON(t *testing.T, v any) string {
	t.Helper()
	s, err := serdejson.MarshalSortedString(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func wantJSON(t *testing.T, got any, want string) {
	t.Helper()
	if s := pqJSON(t, got); s != want {
		t.Fatalf("got %s\nwant %s", s, want)
	}
}

func questionAt(t *testing.T, body map[string]any, i int) map[string]any {
	t.Helper()
	qs, ok := body["questions"].([]any)
	if !ok || len(qs) <= i {
		t.Fatalf("questions = %v", body["questions"])
	}
	return qs[i].(map[string]any)
}

func TestAPendingQuestionIsNotReadFromOutsideTheBotsProjectsDir(t *testing.T) {
	g := newPQ(t)
	g.local.logs["/tmp/foreign.jsonl"] = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"foreign-question","name":"AskUserQuestion","input":{"questions":[{"question":"FOREIGN-QUESTION-7741","options":[{"label":"secret"}]}]}}]}}`
	g.claudeRun(t, "/tmp/foreign.jsonl")
	body := g.get(t, "b")
	wantJSON(t, body, `{"jev_options":null,"questions":null}`)
	if strings.Join(g.local.checked, ",") != "b:/tmp/foreign.jsonl" || len(g.local.reads) != 0 || len(g.jev.calls) != 0 {
		t.Fatalf("checked=%v reads=%v jev=%v", g.local.checked, g.local.reads, g.jev.calls)
	}
}

func TestTheCollapsedPromptGetsItsQuestionAndOptionsFromTheRollout(t *testing.T) {
	g := newPQ(t)
	g.codexLive(t, []string{pqAsk("c1", `[{"title":"「智選 hub 的 menu 最下方」是哪個選單？","options":["左側清單","bot 的「⋯」選單"]}]`)}, pqCollapsed)
	w := g.do(http.MethodGet, "/api/bots/cx/pending-question", "", asUser)
	want(t, w, http.StatusOK, `{"async_screen":{"count":1,"expanded":false},"jev_options":null,"questions":[{"call_id":"c1","header":"","index":0,"multiSelect":false,"options":[{"description":"","label":"左側清單"},{"description":"","label":"bot 的「⋯」選單"}],"question":"「智選 hub 的 menu 最下方」是哪個選單？"}]}`)
}

func TestAcceptedFunctionOutputDoesNotAnswerAnAsyncQuestion(t *testing.T) {
	log := []string{
		pqAsk("accepted-call", `[{"title":"Which account?","options":["Current","Another"]}]`),
		`{"type":"response_item","payload":{"type":"function_call_output","call_id":"accepted-call","output":"{\"accepted\":true}"}}`,
	}
	g := newPQ(t)
	g.codexLive(t, log, pqCollapsed)
	body := g.get(t, "cx")
	if q := questionAt(t, body, 0); q["question"] != "Which account?" || pqJSON(t, q["options"]) != `[{"description":"","label":"Current"},{"description":"","label":"Another"}]` {
		t.Fatalf("%v", q)
	}
	g.rollouts.local[pqSession] = strings.Join(append(log, pqReply("accepted-call", 0)), "\n")
	if body := g.get(t, "cx"); body["questions"] != nil {
		t.Fatalf("only the user reply resolves it: %v", body)
	}
}

func TestAnsweredQuestionsAreNotReturned(t *testing.T) {
	g := newPQ(t)
	g.codexLive(t, []string{pqAsk("done", `[{"title":"答過的？"}]`), pqReply("done", 0), pqAsk("new", `[{"title":"現在這題？"}]`)}, pqCollapsed)
	body := g.get(t, "cx")
	if qs := body["questions"].([]any); len(qs) != 1 || questionAt(t, body, 0)["question"] != "現在這題？" {
		t.Fatalf("%v", body)
	}
}

func TestALaterQuestionOfTheSameCallKeepsItsIndex(t *testing.T) {
	g := newPQ(t)
	g.codexLive(t, []string{pqAsk("c1", `[{"title":"A?"},{"title":"B?","options":["x"]}]`), pqReply("c1", 0)}, pqCollapsed)
	wantJSON(t, g.get(t, "cx")["questions"], `[{"call_id":"c1","header":"","index":1,"multiSelect":false,"options":[{"description":"","label":"x"}],"question":"B?"}]`)
}

func TestASkippedQuestionDegradesInsteadOfGuessingTheLastOne(t *testing.T) {
	g := newPQ(t)
	g.codexLive(t, []string{pqAsk("c1", `[{"title":"Pick a size?","options":["S","M"]},{"title":"Your name?"}]`)}, "• Pick a size?\n  • S\n  • M\n  Your name?\n"+pqCollapsed)
	wantJSON(t, g.get(t, "cx"), `{"async_screen":{"count":1,"expanded":false},"jev_options":null,"questions":null}`)
}

func TestAVisibleSkippedQuestionDoesNotMakeItThePendingOne(t *testing.T) {
	g := newPQ(t)
	g.codexLive(t, []string{pqAsk("c1", `[{"title":"Q1?"}]`), pqAsk("c2", `[{"title":"Q2?"}]`)}, "• Q2?\n"+pqCollapsed)
	wantJSON(t, g.get(t, "cx"), `{"async_screen":{"count":1,"expanded":false},"jev_options":null,"questions":null}`)
}

func TestTheLiveSessionWinsOverAStaleDBSession(t *testing.T) {
	const old = "01a15bc3-0000-0000-0000-000000000001"
	g := newPQ(t)
	live := pqSession
	g.codex(t, map[string][]string{old: {pqAsk("c-old", `[{"title":"舊 session 的題目？"}]`)}, pqSession: {pqAsk("c-new", `[{"title":"新 session 的題目？"}]`)}}, pqCollapsed, &live, old)
	body := g.get(t, "cx")
	if qs := body["questions"].([]any); len(qs) != 1 || questionAt(t, body, 0)["question"] != "新 session 的題目？" {
		t.Fatalf("%v", body)
	}
}

func TestWithoutALiveSessionTheQuestionMustBeVisibleOnScreen(t *testing.T) {
	log := map[string][]string{pqSession: {pqAsk("c1", `[{"title":"舊 session 的題目？"}]`)}}
	g := newPQ(t)
	g.codex(t, log, pqCollapsed, nil, pqSession)
	wantJSON(t, g.get(t, "cx"), `{"async_screen":{"count":1,"expanded":false},"jev_options":null,"questions":null}`)
	g = newPQ(t)
	g.codex(t, log, "• 舊 session 的題目？\n"+pqCollapsed, nil, pqSession)
	if q := questionAt(t, g.get(t, "cx"), 0); q["question"] != "舊 session 的題目？" {
		t.Fatalf("%v", q)
	}
}

func TestAnExpandedPanelReturnsTheQuestionItShows(t *testing.T) {
	g := newPQ(t)
	g.codexLive(t, []string{pqAsk("c1", `[{"title":"Your name?"}]`), pqAsk("c2", `[{"title":"別題？"}]`)},
		"• 別題？\n• Queued follow-up inputs\n  Your name?\n  Type your answer\n  enter submit   ^] skip   shift+→ main prompt\n")
	body := g.get(t, "cx")
	if qs := body["questions"].([]any); len(qs) != 1 || questionAt(t, body, 0)["question"] != "Your name?" {
		t.Fatalf("%v", body)
	}
	wantJSON(t, body["async_screen"], `{"count":1,"expanded":true}`)
}

func TestAQuestionThatIsOnlyASubstringOfThePanelTitleIsNotReturned(t *testing.T) {
	g := newPQ(t)
	g.codexLive(t, []string{pqAsk("c1", `[{"title":"Name?"}]`)}, "• Queued follow-up inputs\n  Full Name?\n  Type your answer\n  enter submit   ^] skip   shift+→ main prompt\n")
	wantJSON(t, g.get(t, "cx"), `{"async_screen":{"count":1,"expanded":true},"jev_options":null,"questions":null}`)
}

func TestNoPromptOnScreenMeansNoQuestion(t *testing.T) {
	g := newPQ(t)
	g.codexLive(t, []string{pqAsk("c1", `[{"title":"Q?"}]`)}, "› Ask Codex to do anything\n")
	wantJSON(t, g.get(t, "cx"), `{"async_screen":null,"jev_options":null,"questions":null}`)
}

func TestWithoutARolloutOnlyTheScreenStateComesBack(t *testing.T) {
	g := newPQ(t)
	g.codex(t, nil, pqCollapsed, nil, "no-such-session")
	wantJSON(t, g.get(t, "cx"), `{"async_screen":{"count":1,"expanded":false},"jev_options":null,"questions":null}`)
}

type pqSnapshots struct {
	snap *codexasync.Snapshot
	ok   bool
}

func (f pqSnapshots) Snapshot(context.Context, db.Bot, db.Run) (*codexasync.Snapshot, bool) {
	return f.snap, f.ok
}

func TestACodexSnapshotIsUsedOnlyWhenItWasRead(t *testing.T) {
	g := newPQ(t)
	g.codexRun(t, pqSession)
	snap := &codexasync.Snapshot{Screen: codexasync.AsyncScreen{Count: 2}, Questions: []codexasync.AsyncQuestion{{CallID: "c", Title: "T?"}}}
	rt := runtime.Load()
	rt.CodexAsync = pqSnapshots{snap: snap}
	wantJSON(t, g.get(t, "cx"), `{"async_screen":null,"jev_options":null,"questions":null}`)
	rt.CodexAsync = pqSnapshots{ok: true}
	wantJSON(t, g.get(t, "cx"), `{"async_screen":null,"jev_options":null,"questions":null}`)
	rt.CodexAsync = pqSnapshots{snap: snap, ok: true}
	wantJSON(t, g.get(t, "cx"), `{"async_screen":{"count":2,"expanded":false},"jev_options":null,"questions":[{"call_id":"c","header":"","index":0,"multiSelect":false,"options":[],"question":"T?"}]}`)
}

func TestAnUnreadableCodexScreenAnswersAllNulls(t *testing.T) {
	g := newPQ(t)
	g.codexRun(t, pqSession)
	wantJSON(t, g.get(t, "cx"), `{"async_screen":null,"jev_options":null,"questions":null}`)
}

func (g *pqRig) remoteCodex(t *testing.T, log string) {
	t.Helper()
	g.exec(t, "UPDATE projects SET host='m4p' WHERE id='p'")
	g.rollouts.remote = log
	live := pqSession
	g.codex(t, nil, pqCollapsed, &live, pqSession)
}

func TestRemoteCodexKeepsSkipAndReplyReconciliationAndLiveSessionIsolation(t *testing.T) {
	g := newPQ(t)
	g.remoteCodex(t, strings.Join([]string{pqAsk("first", `[{"title":"Skipped?"}]`), pqAsk("second", `[{"title":"Still queued?","options":["Yes"]}]`)}, "\n"))
	if body := g.get(t, "cx"); body["questions"] != nil {
		t.Fatalf("two unresolved calls for one queue item must degrade: %v", body)
	}
	g.panes.SetPlain(pqPane, "• Queued follow-up inputs\n  Still queued?\n  Type your answer\n  enter submit   ^] skip   shift+→ main prompt\n")
	if q := questionAt(t, g.get(t, "cx"), 0); q["question"] != "Still queued?" {
		t.Fatalf("%v", q)
	}
	g.sessions.live[pqPane] = "new-session"
	g.rollouts.remote = pqAsk("third", `[{"title":"New question?"}]`) + "\n" + pqReply("third", 0)
	g.panes.SetPlain(pqPane, pqCollapsed)
	if body := g.get(t, "cx"); body["questions"] != nil {
		t.Fatalf("answered question is not pending in new session: %v", body)
	}
}

func TestRemoteCodexDiscardsATailWhenTheSessionChangesDuringSSH(t *testing.T) {
	g := newPQ(t)
	g.remoteCodex(t, pqAsk("old", `[{"title":"Old question?"}]`))
	g.rollouts.onRemote = func() { g.sessions.mu.Lock(); g.sessions.live[pqPane] = "new-session"; g.sessions.mu.Unlock() }
	wantJSON(t, g.get(t, "cx"), `{"async_screen":{"count":1,"expanded":false},"jev_options":null,"questions":null}`)
	if g.rollouts.remotes != 1 {
		t.Fatalf("reads = %d", g.rollouts.remotes)
	}
}

func TestRemoteCodexLosingALiveBindingDuringSSHCannotRelaxToDBFallback(t *testing.T) {
	g := newPQ(t)
	g.remoteCodex(t, pqAsk("old", `[{"title":"Old question?"}]`))
	g.panes.SetPlain(pqPane, "Old question?\n"+pqCollapsed)
	g.rollouts.onRemote = func() { g.sessions.mu.Lock(); delete(g.sessions.live, pqPane); g.sessions.mu.Unlock() }
	wantJSON(t, g.get(t, "cx"), `{"async_screen":{"count":1,"expanded":false},"jev_options":null,"questions":null}`)
}

func TestRemoteCodexDBSessionFallbackStillRequiresTheTitleOnScreen(t *testing.T) {
	g := newPQ(t)
	g.remoteCodex(t, pqAsk("fallback", `[{"title":"Fallback question?"}]`))
	delete(g.sessions.live, pqPane)
	if body := g.get(t, "cx"); body["questions"] != nil {
		t.Fatalf("%v", body)
	}
	g.panes.SetPlain(pqPane, "Fallback question?\n"+pqCollapsed)
	if q := questionAt(t, g.get(t, "cx"), 0); q["question"] != "Fallback question?" {
		t.Fatalf("%v", q)
	}
}

const pqAskLine = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"AskUserQuestion","input":{"questions":[{"question":"連線方式？","header":"連線","multiSelect":false,"options":[{"label":"內網 http","description":"流量留在 VPC"},{"label":"公網 https","description":"拿掉白名單"}]}]}}]}}`

func TestALocalBotReadsItsOwnTranscriptTailAndAsksJevWithAFreshRead(t *testing.T) {
	g := newPQ(t)
	g.local.allowed = true
	g.local.logs["/home/me/.claude/projects/-w/s.jsonl"] = pqAskLine
	g.jev.hint = map[string]any{"ledger_id": "L1", "questions": []any{map[string]any{"index": 0, "scores": []any{0.9, 0.05}, "suggested": 0}}}
	g.claudeRun(t, "/home/me/.claude/projects/-w/s.jsonl")
	w := g.do(http.MethodGet, "/api/bots/b/pending-question", "", asUser)
	want(t, w, http.StatusOK, `{"jev_options":{"ledger_id":"L1","questions":[{"index":0,"scores":[0.9,0.05],"suggested":0}]},"questions":[{"header":"連線","multiSelect":false,"options":[{"description":"流量留在 VPC","label":"內網 http"},{"description":"拿掉白名單","label":"公網 https"}],"question":"連線方式？"}]}`)
	if got := strings.Join(g.local.reads, ","); got != fmt.Sprintf("/home/me/.claude/projects/-w/s.jsonl:%d", pendingquestion.TailBytes) {
		t.Fatalf("reads = %s", got)
	}
	if len(g.jev.calls) != 1 || !strings.HasPrefix(g.jev.calls[0], "b:rb:toolu_1:true:{\"questions\":[{\"header\":\"連線\"") || len(g.remote.calls) != 0 {
		t.Fatalf("jev = %v remote = %v", g.jev.calls, g.remote.calls)
	}
}

func TestALocalBotNeverTakesTheRemotePath(t *testing.T) {
	for _, path := range []any{nil, "", "  \t"} {
		g := newPQ(t)
		g.local.allowed = true
		g.claudeRun(t, path)
		wantJSON(t, g.get(t, "b"), `{"jev_options":null,"questions":null}`)
		if len(g.remote.calls)+len(g.local.checked)+len(g.local.reads)+len(g.jev.calls) != 0 {
			t.Fatalf("%v: remote=%v checked=%v reads=%v", path, g.remote.calls, g.local.checked, g.local.reads)
		}
	}
}

func TestALocalTranscriptThatCannotBeReadOrHasNoQuestionIsNull(t *testing.T) {
	empty, answered := "", pqAskLine+"\n"+`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"User answered"}]}}`
	for _, log := range []*string{nil, &empty, &answered} {
		g := newPQ(t)
		g.local.allowed = true
		if log != nil {
			g.local.logs["/t.jsonl"] = *log
		}
		g.claudeRun(t, "/t.jsonl")
		wantJSON(t, g.get(t, "b"), `{"jev_options":null,"questions":null}`)
		if len(g.local.reads) != 1 || len(g.jev.calls) != 0 {
			t.Fatalf("reads=%v jev=%v", g.local.reads, g.jev.calls)
		}
	}
}

func (g *pqRig) remoteClaude(t *testing.T, log string, ok, fresh bool) {
	t.Helper()
	g.exec(t, "UPDATE projects SET host='m4p' WHERE id='p'")
	g.remote.log, g.remote.ok, g.remote.fresh = log, ok, fresh
	g.claudeRun(t, "/Users/me/.claude-x/projects/-work/99b1f189-867f-4f13-87d7-fb9464ef4041.jsonl")
}

func TestARemoteBotsUnansweredQuestionIsReadOverTheExistingShell(t *testing.T) {
	g := newPQ(t)
	g.remoteClaude(t, pqAskLine, true, true)
	body := g.get(t, "b")
	q := questionAt(t, body, 0)
	if q["question"] != "連線方式？" || q["options"].([]any)[1].(map[string]any)["label"] != "公網 https" || body["jev_options"] != nil {
		t.Fatalf("%v", body)
	}
	if strings.Join(g.remote.calls, ",") != "b:rb:m4p" || len(g.local.checked)+len(g.local.reads) != 0 {
		t.Fatalf("remote=%v local=%v %v", g.remote.calls, g.local.checked, g.local.reads)
	}
}

func TestARemoteReadThatFailedOrFoundNothingIsNull(t *testing.T) {
	for _, c := range []struct {
		log string
		ok  bool
	}{{"", false}, {pqAskLine, false}, {"", true}, {pqAskLine + "\n" + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"User answered"}]}}`, true}} {
		g := newPQ(t)
		g.remoteClaude(t, c.log, c.ok, true)
		wantJSON(t, g.get(t, "b"), `{"jev_options":null,"questions":null}`)
		if len(g.jev.calls) != 0 {
			t.Fatalf("jev = %v", g.jev.calls)
		}
	}
}

func TestARemoteBotGetsJevOptionsThroughTheSameGateWithTheTailsFreshness(t *testing.T) {
	for _, fresh := range []bool{true, false} {
		g := newPQ(t)
		g.remoteClaude(t, pqAskLine, true, fresh)
		g.jev.hint = map[string]any{"questions": []any{}}
		body := g.get(t, "b")
		wantJSON(t, body["jev_options"], `{"questions":[]}`)
		if len(g.jev.calls) != 1 || !strings.HasPrefix(g.jev.calls[0], fmt.Sprintf("b:rb:toolu_1:%v:", fresh)) {
			t.Fatalf("jev = %v", g.jev.calls)
		}
	}
}

func TestAnAskWithoutQuestionsIsNotPendingAndJevIsNotAsked(t *testing.T) {
	for _, input := range []string{`{"other":1}`, `{"questions":[]}`, `{"questions":{}}`, `[1]`} {
		g := newPQ(t)
		g.local.allowed = true
		g.local.logs["/t.jsonl"] = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t9","name":"AskUserQuestion","input":` + input + `}]}}`
		g.claudeRun(t, "/t.jsonl")
		wantJSON(t, g.get(t, "b"), `{"jev_options":null,"questions":null}`)
		if len(g.jev.calls) != 0 {
			t.Fatalf("%s: jev = %v", input, g.jev.calls)
		}
	}
}

func TestPendingQuestionBotKindsAndMissingRowsAnswerLikeRust(t *testing.T) {
	g := newPQ(t)
	want(t, g.do(http.MethodGet, "/api/bots/nope/pending-question", "", asUser), http.StatusNotFound, `{"error":"not_found","what":"bot"}`)
	want(t, g.do(http.MethodGet, "/api/bots/b/pending-question", "", asUser), http.StatusNotFound, `{"error":"not_found","what":"run"}`)
	want(t, g.do(http.MethodGet, "/api/bots/api/pending-question", "", asUser), http.StatusNotFound, `{"error":"not_found","what":"run"}`)
	g.local.allowed = true
	g.local.logs["/api.jsonl"] = pqAskLine
	g.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at, transcript_path) VALUES ('rapi','api','running','idle','pa','api','t','/api.jsonl')")
	want(t, g.do(http.MethodGet, "/api/bots/api/pending-question", "", asUser), http.StatusOK, `{"jev_options":null,"questions":null}`)
	if len(g.local.checked)+len(g.local.reads)+len(g.jev.calls) != 0 {
		t.Fatalf("non-claude bots read nothing: %v %v %v", g.local.checked, g.local.reads, g.jev.calls)
	}
	g.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('rgone','gone','stopping','idle','pg','gone','t')")
	want(t, g.do(http.MethodGet, "/api/bots/gone/pending-question", "", asUser), http.StatusOK, `{"jev_options":null,"questions":null}`)
	g.exec(t, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('rold','oa','exited','idle','po','oa','t')")
	want(t, g.do(http.MethodGet, "/api/bots/oa/pending-question", "", asUser), http.StatusNotFound, `{"error":"not_found","what":"run"}`)
}

func TestPendingQuestionIsForTheUserOnly(t *testing.T) {
	g := newPQ(t)
	for _, c := range []struct {
		bot     string
		headers []string
	}{{"b", asPlain}, {"plain", asPlain}, {"b", asAGM}, {"agm", asAGM}} {
		if w := g.do(http.MethodGet, "/api/bots/"+c.bot+"/pending-question", "", c.headers); w.Code != http.StatusForbidden {
			t.Fatalf("%v on %s: %d %s", c.headers, c.bot, w.Code, w.Body)
		}
	}
	if len(g.up.hits) != 0 {
		t.Fatalf("upstream = %v", g.up.hits)
	}
}

func TestPendingQuestionWithoutItsDependenciesIsNotWired(t *testing.T) {
	g := newPQ(t)
	g.claudeRun(t, "/t.jsonl")
	g.codexRun(t, pqSession)
	rt := runtime.Load()
	for _, c := range []struct {
		bot, what string
		drop      func()
	}{
		{"b", "jev_hints", func() { rt.Jev = nil }},
		{"b", "pending_question_local", func() { rt.Jev, rt.PendingLocal = g.jev, nil }},
		{"cx", "codex_async_question", func() { rt.CodexAsync = nil }},
	} {
		c.drop()
		w := g.do(http.MethodGet, "/api/bots/"+c.bot+"/pending-question", "", asUser)
		want(t, w, http.StatusServiceUnavailable, `{"error":"unavailable","reason":"not_wired","retryable":false,"what":"`+c.what+`"}`)
	}
	g.exec(t, "UPDATE projects SET host='m4p' WHERE id='p'")
	rt.PendingRemote = nil
	want(t, g.do(http.MethodGet, "/api/bots/b/pending-question", "", asUser), http.StatusServiceUnavailable, `{"error":"unavailable","reason":"not_wired","retryable":false,"what":"pending_question_remote"}`)
	if len(g.up.hits) != 0 {
		t.Fatalf("upstream = %v", g.up.hits)
	}
}

func TestPendingQuestionGoesToRustUntilCoreIsConfigured(t *testing.T) {
	g := newPQ(t)
	reset()
	if w := g.do(http.MethodGet, "/api/bots/b/pending-question", "", asUser); w.Code != http.StatusTeapot || strings.Join(g.up.hits, ",") != "GET /api/bots/b/pending-question" {
		t.Fatalf("%d %v", w.Code, g.up.hits)
	}
}

func TestPendingQuestionWireShapeIsRusts(t *testing.T) {
	src, err := os.ReadFile("../../../../daemon/src/runners/pending_question.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		`json!({"questions": null, "jev_options": null})`,
		`json!({"questions": null, "jev_options": null, "async_screen": null})`,
		`json!({"label": o, "description": ""})`,
		`json!({"question": q.title, "header": "", "multiSelect": false, "options": options, "call_id": q.call_id, "index": q.index})`,
		`"questions": if questions.is_empty() { Value::Null } else { Value::Array(questions) },`,
		`"async_screen": {"expanded": snap.screen.expanded, "count": snap.screen.count},`,
		`json!({"questions": input.get("questions").cloned(), "jev_options": jev_options})`,
		`run.transcript_path.clone().filter(|p| !p.trim().is_empty())`,
		`if bot.kind == "codex" {`,
		`if bot.kind != "claude" {`,
		`LcError::NotFound("bot".into())`,
		`LcError::NotFound("run".into())`,
		`read_tail(std::path::Path::new(&path), TAIL_BYTES)).await.ok().flatten();
        (log, true)`,
	} {
		if !strings.Contains(string(src), f) {
			t.Fatalf("pending_question.rs no longer has %q", f)
		}
	}
	api, err := os.ReadFile("../../../../daemon/src/api.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(api), `.route("/bots/{id}/pending-question", get(crate::runners::pending_question::get_pending_question))`) {
		t.Fatal("api.rs route changed")
	}
}

type pqRemoteDeps struct {
	g     *pqRig
	mu    sync.Mutex
	tail  string
	reads int
}

func (d *pqRemoteDeps) Run(ctx context.Context, id string) (r *db.Run, err error) {
	err = d.g.store.Read(func(q db.CoreConn) error { r, err = db.Fetch[db.Run](ctx, q, id); return err })
	return r, err
}

func (d *pqRemoteDeps) BotHost(ctx context.Context, bot string) (h string, err error) {
	err = d.g.store.Read(func(q db.CoreConn) error { h, err = db.BotHost(ctx, q, bot); return err })
	return h, err
}

func (*pqRemoteDeps) Fence(_ context.Context, host string) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: 1}, nil
}

func (*pqRemoteDeps) IsCurrent(context.Context, ports.HostFence) bool { return true }

func (*pqRemoteDeps) LiveSession(context.Context, db.Run) (string, bool) {
	return "99b1f189-867f-4f13-87d7-fb9464ef4041", true
}

func (d *pqRemoteDeps) TailForSession(context.Context, db.Bot, db.Run, string, string, int64) (string, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads++
	return d.tail, true, nil
}

func TestARemoteBotsPollingIsThrottledAndOnlyTheRealReadIsFreshForJev(t *testing.T) {
	g := newPQ(t)
	g.remoteClaude(t, "", false, false)
	d := &pqRemoteDeps{g: g, tail: pqAskLine}
	rem := pendingquestion.NewRemote(d, appstate.NewBackground())
	now := time.Now()
	rem.Clock = func(string) time.Time { return now }
	runtime.Load().PendingRemote = rem
	for range 3 {
		if q := questionAt(t, g.get(t, "b"), 0); q["question"] != "連線方式？" {
			t.Fatal(q)
		}
	}
	if d.reads != 1 || len(g.remote.calls) != 0 {
		t.Fatalf("reads = %d", d.reads)
	}
	var fresh []string
	for _, c := range g.jev.calls {
		fresh = append(fresh, strings.Split(c, ":")[3])
	}
	if strings.Join(fresh, ",") != "true,false,false" {
		t.Fatalf("jev fresh = %v", fresh)
	}
	d.mu.Lock()
	d.tail = pqAskLine + "\n" + `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1"}]}}`
	d.mu.Unlock()
	now = now.Add(pendingquestion.FreshFor)
	wantJSON(t, g.get(t, "b"), `{"jev_options":null,"questions":null}`)
	if d.reads != 2 {
		t.Fatal(d.reads)
	}
}
