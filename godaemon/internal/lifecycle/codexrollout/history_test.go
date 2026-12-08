package codexrollout

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func bind(host string, home *string, thread string) Binding {
	return Binding{Host: host, CodexHome: home, ThreadID: thread}
}

func TestTheRealItemsResponseShapeIsParsed(t *testing.T) {
	raw, err := serdejson.DecodeAny(`{"data": [
		{"turnId": "t2", "item": {"type": "agentMessage", "id": "m2", "text": "done", "phase": "final_answer", "memoryCitation": null}, "startedAtMs": 1, "completedAtMs": 2},
		{"turnId": "t2", "item": {"type": "commandExecution", "id": "c1", "command": "ls"}},
		{"turnId": "t2", "item": {"type": "userMessage", "id": "u2", "content": [{"type": "text", "text": "line1\nline2", "text_elements": []}, {"type": "localImage", "path": "/x.png"}]}}
	], "nextCursor": "c", "backwardsCursor": "b"}`)
	if err != nil {
		t.Fatal(err)
	}
	page, err := ParseItemsPage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor == nil || *page.NextCursor != "c" {
		t.Fatalf("nextCursor=%v", page.NextCursor)
	}
	wantPhase := "final_answer"
	if !page.Data[0].Kind.Equal(ItemKind{Type: ItemKindAssistant, AssistantText: "done", AssistantPhase: &wantPhase}) {
		t.Fatalf("data[0]=%+v", page.Data[0])
	}
	if page.Data[1].Kind.Type != ItemKindOther {
		t.Fatalf("data[1]=%+v", page.Data[1])
	}
	if !page.Data[2].Kind.Equal(ItemKind{Type: ItemKindUser, UserParts: []string{"line1\nline2"}}) {
		t.Fatalf("data[2]=%+v", page.Data[2])
	}
	if !IsUserText(page.Data[2], "line1\nline2") || IsUserText(page.Data[2], "line1") {
		t.Fatal("IsUserText mismatch")
	}
	badRaw, _ := serdejson.DecodeAny(`{"nope": 1}`)
	if _, err := ParseItemsPage(badRaw); err == nil {
		t.Fatal("expected malformed error")
	} else if he, ok := err.(*HistoryError); !ok || he.Kind != HistoryErrMalformed {
		t.Fatalf("err=%v", err)
	}
	turnsRaw, _ := serdejson.DecodeAny(`{"data": [{"id": "t1", "status": "interrupted", "items": []}]}`)
	turns, err := ParseTurnsPage(turnsRaw)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns.Data) != 1 || turns.Data[0] != (TurnInfo{ID: "t1", Status: "interrupted"}) {
		t.Fatalf("turns=%+v", turns.Data)
	}
}

func TestASplitUserMessageMatchesOnlyWhenItConcatenatesToThePrompt(t *testing.T) {
	item := Item{TurnID: "t", ItemID: "u", Kind: ItemKind{Type: ItemKindUser, UserParts: []string{"ab", "cd"}}}
	if !IsUserText(item, "abcd") || !IsUserText(item, "ab") || IsUserText(item, "abc") {
		t.Fatal("split user message match mismatch")
	}
}

func TestItemsSinceReadsOnlyWhatIsAfterTheBaseline(t *testing.T) {
	ctx := context.Background()
	src := NewStubSource()
	b := bind("local", nil, "th1")
	src.PushUser(b, "t1", "u1", "old")
	src.PushFinal(b, "t1", "a1", "old reply")
	c := &stubConn{src: src, binding: b}

	base, err := newestItem(ctx, c)
	if err != nil || base == nil || *base != "a1" {
		t.Fatalf("base=%v err=%v", base, err)
	}
	gotEmpty, err := itemsSince(ctx, c, base)
	if err != nil || len(gotEmpty) != 0 {
		t.Fatalf("got=%v err=%v", gotEmpty, err)
	}
	src.PushUser(b, "t2", "u2", "new")
	src.PushFinal(b, "t2", "a2", "new reply")
	got, err := itemsSince(ctx, c, base)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(got))
	for i, it := range got {
		ids[i] = it.ItemID
	}
	if !slices.Equal(ids, []string{"u2", "a2"}) {
		t.Fatalf("ids=%v", ids)
	}

	empty := bind("local", nil, "th-empty")
	e := &stubConn{src: src, binding: empty}
	if newest, err := newestItem(ctx, e); err != nil || newest != nil {
		t.Fatalf("newest=%v err=%v", newest, err)
	}
	src.PushUser(empty, "t1", "u1", "first")
	gotFirst, err := itemsSince(ctx, e, nil)
	if err != nil || len(gotFirst) != 1 {
		t.Fatalf("gotFirst=%v err=%v", gotFirst, err)
	}
}

func TestAMissingBaselineIsAnErrorNotAnEmptyAnswer(t *testing.T) {
	ctx := context.Background()
	src := NewStubSource()
	b := bind("local", nil, "th1")
	src.PushUser(b, "t1", "u1", "x")
	c := &stubConn{src: src, binding: b}
	gone := "gone"
	if _, err := itemsSince(ctx, c, &gone); err == nil {
		t.Fatal("expected error for missing baseline")
	}
	for i := 0; i < int(historyPageLimit)*historyMaxPages+5; i++ {
		src.Push(b, "t9", fmt.Sprintf("x%d", i), ItemKind{Type: ItemKindOther})
	}
	u1 := "u1"
	if _, err := itemsSince(ctx, c, &u1); err == nil {
		t.Fatal("expected error when baseline outside page budget")
	}
}

func TestTheReplyIsTheFinalAnswerOfOurOwnTurn(t *testing.T) {
	it := func(turn, id string, kind ItemKind) Item {
		return Item{TurnID: turn, ItemID: id, Kind: kind}
	}
	user := func(txt string) ItemKind { return ItemKind{Type: ItemKindUser, UserParts: []string{txt}} }
	fin := func(txt string) ItemKind {
		p := "final_answer"
		return ItemKind{Type: ItemKindAssistant, AssistantText: txt, AssistantPhase: &p}
	}
	com := func(txt string) ItemKind {
		p := "commentary"
		return ItemKind{Type: ItemKindAssistant, AssistantText: txt, AssistantPhase: &p}
	}
	sent := []string{"跑測試"}
	okItems := []Item{
		it("t2", "a", fin("測試全過")),
		it("t2", "c", com("先跑")),
		it("t2", "u", user("跑測試")),
		it("t1", "o", fin("舊的")),
	}
	if got, ok := ReplyAfter(okItems, sent); !ok || got != "測試全過" {
		t.Fatalf("got=%q,%v", got, ok)
	}
	running := []Item{it("t2", "c", com("先跑")), it("t2", "u", user("跑測試"))}
	if _, ok := ReplyAfter(running, sent); ok {
		t.Fatal("expected none when no final_answer")
	}
	noPhase := []Item{it("t2", "a", ItemKind{Type: ItemKindAssistant, AssistantText: "hi"}), it("t2", "u", user("跑測試"))}
	if _, ok := ReplyAfter(noPhase, sent); ok {
		t.Fatal("expected none without phase")
	}
	nextTurn := []Item{it("t3", "a3", fin("別人的")), it("t3", "u3", user("下一句")), it("t2", "u", user("跑測試"))}
	if _, ok := ReplyAfter(nextTurn, sent); ok {
		t.Fatal("expected none when user message followed")
	}
	if _, ok := ReplyAfter(okItems, []string{"沒送過"}); ok {
		t.Fatal("expected none for unsent prompt")
	}
}

type fakePipeProc struct {
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	killFn  func()
}

func (p *fakePipeProc) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakePipeProc) Stdout() io.Reader     { return p.stdoutR }
func (p *fakePipeProc) Kill() error {
	if p.killFn != nil {
		p.killFn()
	}
	return nil
}

type fakeStdioLauncher struct{}

func (l *fakeStdioLauncher) Start(ctx context.Context, program string, args []string, env map[string]string) (StdioProcess, error) {
	if program == "/nonexistent/codex" {
		return nil, newHistoryErr(HistoryErrUnavailable, "not found")
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	proc := &fakePipeProc{
		stdinW:  inW,
		stdoutR: outR,
		killFn: func() {
			_ = inW.Close()
			_ = inR.Close()
			_ = outW.Close()
		},
	}
	go func() {
		defer outW.Close()
		defer inR.Close()
		scanner := bufio.NewScanner(inR)
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.Contains(line, `"method":"initialize"`):
				_, _ = io.WriteString(outW, `{"method":"configWarning","params":{}}`+"\n")
				_, _ = io.WriteString(outW, `{"id":1,"result":{"codexHome":"x"}}`+"\n")
			case strings.Contains(line, `"method":"initialized"`):
			case strings.Contains(line, "thread/items/list"):
				home := env["CODEX_HOME"]
				_, _ = io.WriteString(outW, fmt.Sprintf(`{"id":2,"result":{"data":[{"turnId":"t","item":{"type":"userMessage","id":%q,"content":[{"type":"text","text":"hi"}]}}],"nextCursor":null}}`+"\n", home))
			case strings.Contains(line, "thread/turns/list"):
				_, _ = io.WriteString(outW, `{"id":3,"error":{"code":-32601,"message":"nope"}}`+"\n")
			}
		}
	}()
	return proc, nil
}

func TestTheAppServerConnSpeaksJSONRPCOverStdio(t *testing.T) {
	ctx := context.Background()
	launcher := &fakeStdioLauncher{}
	home := "/tmp/agm-home-a"
	b := bind("local", &home, "th1")
	c, err := startAppServerConn(ctx, launcher, "codex", b, "0.1.0", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	page, err := c.ItemsDesc(ctx, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 1 || page.Data[0].ItemID != "/tmp/agm-home-a" {
		t.Fatalf("itemID=%v", page.Data)
	}
	_, err = c.TurnsDesc(ctx, nil, 10)
	var he *HistoryError
	if !errors.As(err, &he) || he.Kind != HistoryErrRPC || he.Message != "nope" {
		t.Fatalf("err=%v", err)
	}
	_ = c.Close()

	_, err = startAppServerConn(ctx, launcher, "/nonexistent/codex", b, "0.1.0", 5*time.Second)
	if !errors.As(err, &he) || he.Kind != HistoryErrUnavailable {
		t.Fatalf("err=%v want unavailable", err)
	}
}

type fakeHistoryEnv struct {
	mu      sync.Mutex
	db      *sql.DB
	hook    *HistoryHook
	enabled bool
	hosts   map[string]string
	bots    map[string]db.Bot
	runs    map[string]db.Run
}

func newFakeHistoryEnv(t *testing.T, projectHost string) (*fakeHistoryEnv, string) {
	t.Helper()
	projID := db.NewULID()
	seed := fmt.Sprintf(
		"INSERT INTO projects (id, path, label, host, created_at) VALUES ('%s', '%s', 'proj', '%s', '2026-10-25T00:00:00.000Z');",
		projID, t.TempDir(), projectHost,
	)
	_, ro := testdb.Fresh(t, seed)
	return &fakeHistoryEnv{
		db:      ro,
		hook:    NewHistoryHook(nil),
		enabled: true,
		hosts:   make(map[string]string),
		bots:    make(map[string]db.Bot),
		runs:    make(map[string]db.Run),
	}, projID
}

func (e *fakeHistoryEnv) Enabled(_ context.Context) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.enabled
}

func (e *fakeHistoryEnv) setEnabled(on bool) {
	e.mu.Lock()
	e.enabled = on
	e.mu.Unlock()
}

func (e *fakeHistoryEnv) Source() HistorySource {
	return e.hook.Get()
}

func (e *fakeHistoryEnv) BotHost(ctx context.Context, botID string) (string, bool) {
	e.mu.Lock()
	if h, ok := e.hosts[botID]; ok {
		e.mu.Unlock()
		return h, true
	}
	e.mu.Unlock()
	var host string
	err := e.db.QueryRowContext(ctx, "SELECT p.host FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?", botID).Scan(&host)
	if err != nil {
		return "", false
	}
	return host, true
}

func (e *fakeHistoryEnv) CodexHome(_ context.Context, bot db.Bot) (string, bool) {
	var envMap map[string]string
	if err := serdejson.UnmarshalString(bot.EnvJSON, &envMap); err == nil {
		if v := strings.TrimSpace(envMap["CODEX_HOME"]); v != "" {
			return v, true
		}
	}
	return "/fake-home/.codex", true
}

func (e *fakeHistoryEnv) CodexProgram(_ context.Context) string {
	return "/nonexistent/fake-history-env-codex"
}

func makeCodexBotAndRun(projID string, session *string, envJSON string) (db.Bot, db.Run) {
	botID := db.NewULID()
	bot := db.NewBot(botID, projID, "hist-bot-"+botID, "codex", "tok", "2026-10-25T00:00:00.000Z")
	if envJSON != "" {
		bot.EnvJSON = envJSON
	}
	runID := db.NewULID()
	run := db.NewRun(runID, botID, "running", "2026-10-25T00:00:00.000Z")
	run.AgentStatus = "idle"
	run.NativeSessionID = session
	return bot, run
}

func TestTheBindingIsStrictAndSurvivesADaemonRestart(t *testing.T) {
	ctx := context.Background()
	env, projID := newFakeHistoryEnv(t, localHost)
	stub := NewStubSource()
	env.hook.Set(stub)
	env.hosts["any"] = localHost

	envJSON, _ := serdejson.MarshalString(map[string]string{"CODEX_HOME": "/srv/codex-a"})
	bot, run := makeCodexBotAndRun(projID, strPtr("thread-1"), envJSON)
	env.hosts[bot.ID] = localHost

	_, b, ok := Eligible(ctx, env, bot, run)
	if !ok {
		t.Fatal("expected eligible")
	}
	wantHome := "/srv/codex-a"
	if !b.Equal(Binding{Host: localHost, CodexHome: &wantHome, ThreadID: "thread-1"}) {
		t.Fatalf("binding=%+v", b)
	}

	stub.PushUser(b, "t1", "u1", "hello")
	reloaded := run
	_, again, ok := Eligible(ctx, env, bot, reloaded)
	if !ok || !again.Equal(b) {
		t.Fatalf("again=%+v,%v", again, ok)
	}
	m, ok := MarkBaseline(ctx, env, bot, reloaded)
	if !ok || m.After == nil || *m.After != "u1" {
		t.Fatalf("mark=%+v,%v", m, ok)
	}

	bot2, noSession := makeCodexBotAndRun(projID, nil, "")
	env.hosts[bot2.ID] = localHost
	if _, _, ok := Eligible(ctx, env, bot2, noSession); ok {
		t.Fatal("expected no session to be ineligible")
	}

	bot3, odd := makeCodexBotAndRun(projID, strPtr("../../etc"), "")
	env.hosts[bot3.ID] = localHost
	if _, _, ok := Eligible(ctx, env, bot3, odd); ok {
		t.Fatal("expected path traversal session to be ineligible")
	}

	notCodex := bot
	notCodex.Kind = "claude"
	if _, _, ok := Eligible(ctx, env, notCodex, run); ok {
		t.Fatal("expected non-codex bot to be ineligible")
	}

	env.setEnabled(false)
	if _, _, ok := Eligible(ctx, env, bot, run); ok {
		t.Fatal("expected disabled codex_history to be ineligible")
	}
}

func TestARemoteHostHasItsOwnBindingAndALocalOnlySourceDeclinesIt(t *testing.T) {
	ctx := context.Background()
	env, projID := newFakeHistoryEnv(t, "mac_builder")
	bot, run := makeCodexBotAndRun(projID, strPtr("thread-1"), "")
	env.hosts[bot.ID] = "mac_builder"

	env.hook.Set(NewLocalOnlyStubSource())
	if _, _, ok := Eligible(ctx, env, bot, run); ok {
		t.Fatal("local-only source must decline remote bot")
	}
	appSrc := &AppServerSource{}
	if appSrc.Supports("mac_builder") || !appSrc.Supports(localHost) {
		t.Fatal("AppServerSource.Supports mismatch")
	}

	stub := NewStubSource()
	env.hook.Set(stub)
	_, b, ok := Eligible(ctx, env, bot, run)
	if !ok || b.Host != "mac_builder" || b.CodexHome != nil || b.ThreadID != "thread-1" {
		t.Fatalf("b=%+v,%v", b, ok)
	}
	localHome := "/srv/codex-a"
	local := Binding{Host: localHost, CodexHome: &localHome, ThreadID: "thread-1"}
	stub.PushUser(local, "t1", "u-local", "same text")
	stub.PushUser(b, "t1", "u-remote", "other")
	m, ok := MarkBaseline(ctx, env, bot, run)
	if !ok || m.After == nil || *m.After != "u-remote" {
		t.Fatalf("mark=%+v,%v", m, ok)
	}
}

func TestTheExactReplyComesFromOurOwnTurnOnly(t *testing.T) {
	ctx := context.Background()
	env, projID := newFakeHistoryEnv(t, localHost)
	stub := NewStubSource()
	env.hook.Set(stub)
	bot, run := makeCodexBotAndRun(projID, strPtr("thread-1"), "")
	env.hosts[bot.ID] = localHost
	_, b, ok := Eligible(ctx, env, bot, run)
	if !ok {
		t.Fatal("expected eligible")
	}
	sent := []string{"跑測試"}

	stub.PushUser(b, "t1", "u1", "跑測試")
	if _, ok := ExactReply(ctx, env, bot, run, sent); ok {
		t.Fatal("expected none before answer")
	}
	com := "commentary"
	stub.Push(b, "t1", "c1", ItemKind{Type: ItemKindAssistant, AssistantText: "先跑", AssistantPhase: &com})
	if _, ok := ExactReply(ctx, env, bot, run, sent); ok {
		t.Fatal("commentary is not final_answer")
	}
	stub.PushFinal(b, "t1", "a1", "測試全過")
	if got, ok := ExactReply(ctx, env, bot, run, sent); !ok || got != "測試全過" {
		t.Fatalf("got=%q,%v", got, ok)
	}

	stub.PushUser(b, "t2", "u2", "別的問題")
	stub.PushFinal(b, "t2", "a2", "別人的答案")
	if got, ok := ExactReply(ctx, env, bot, run, sent); !ok || got != "測試全過" {
		t.Fatalf("got=%q,%v", got, ok)
	}
	if got, ok := ExactReply(ctx, env, bot, run, []string{"別的問題"}); !ok || got != "別人的答案" {
		t.Fatalf("got=%q,%v", got, ok)
	}

	stub.Fail(true)
	if _, ok := ExactReply(ctx, env, bot, run, []string{"別的問題"}); ok {
		t.Fatal("RPC error must return false")
	}
}

func TestInterruptionIsOnlyEverPositiveEvidence(t *testing.T) {
	ctx := context.Background()
	env, projID := newFakeHistoryEnv(t, localHost)
	stub := NewStubSource()
	env.hook.Set(stub)
	bot, run := makeCodexBotAndRun(projID, strPtr("thread-1"), "")
	env.hosts[bot.ID] = localHost
	_, b, ok := Eligible(ctx, env, bot, run)
	if !ok {
		t.Fatal("expected eligible")
	}
	sent := []string{"長任務"}

	if InterruptedAfter(ctx, env, bot, run, sent) {
		t.Fatal("expected false before prompt in history")
	}
	stub.PushUser(b, "t1", "u1", "長任務")
	stub.SetTurn(b, "t1", "inProgress")
	if InterruptedAfter(ctx, env, bot, run, sent) {
		t.Fatal("expected false while inProgress")
	}
	stub.SetTurn(b, "t0", "interrupted")
	if InterruptedAfter(ctx, env, bot, run, sent) {
		t.Fatal("expected false when another turn was interrupted")
	}
	stub.SetTurn(b, "t1", "interrupted")
	if !InterruptedAfter(ctx, env, bot, run, sent) {
		t.Fatal("expected true when our turn is interrupted")
	}
	stub.Fail(true)
	if InterruptedAfter(ctx, env, bot, run, sent) {
		t.Fatal("expected false on RPC error")
	}
}

func TestTheEvidenceSourcesAreCountedSeparately(t *testing.T) {
	before := CurrentCounts()
	Note("delivery", EvidenceStructured)
	Note("delivery", EvidenceRollout)
	Note("delivery", EvidenceScreen)
	after := CurrentCounts()
	if after.StructuredHit <= before.StructuredHit ||
		after.RolloutFallback <= before.RolloutFallback ||
		after.ScreenFallback <= before.ScreenFallback {
		t.Fatalf("counts did not advance: before=%+v after=%+v", before, after)
	}
}
