package hookproc

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/spoolreplay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/sessionpaused"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

var (
	ctx                             = db.WithWriteTxBudget(context.Background(), 30*time.Second)
	_         Interrupts            = (*stop.Service)(nil)
	_         spoolreplay.Processor = (*Processor)(nil)
	errUnused                       = errors.New("unused")
)

type calls struct {
	mu  sync.Mutex
	log []string
}

func (c *calls) add(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = append(c.log, fmt.Sprintf(format, args...))
}

func (c *calls) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.log)
}

func (c *calls) has(s string) bool { return slices.Contains(c.all(), s) }

type fakeHost struct {
	*calls
	epoch      *int64
	moved      bool
	dir        string
	unreadable bool
	ids        hostIDs
	identity   *string
}

type hostIDs struct {
	detected bool
	byName   map[string]quota.IdentityCfg
}

func (i hostIDs) IdentityForHost(_, name string) (quota.IdentityCfg, bool) {
	cfg, ok := i.byName[name]
	return cfg, ok
}
func (i hostIDs) HostToolsDetected(string) bool { return i.detected }

func (h fakeHost) RunIfCurrent(ctx context.Context, _ ports.HostFence, fn func(context.Context) error) (bool, error) {
	if h.moved {
		return false, nil
	}
	return true, fn(ctx)
}
func (h fakeHost) ArmProgress(_ context.Context, run ports.RunID, _ ports.BotID, _ ports.TurnID) {
	h.add("progress %s", run)
}

func (h fakeHost) LocalTranscriptAllowed(_ context.Context, _ db.Bot, path string) bool {
	return h.dir != "" && strings.HasPrefix(path, h.dir)
}
func (h fakeHost) BackgroundStop(_ context.Context, run db.Run, _ any) {
	h.add("background %s", run.ID)
}
func (h fakeHost) ScheduleCodexNoticeCapture(_ ports.BotID, run ports.RunID) {
	h.add("notice %s", run)
}
func (h fakeHost) ClearLimitHitOlderThan(_ context.Context, bot db.Bot, _ time.Time) {
	h.add("clear_limit %s", bot.ID)
}
func (h fakeHost) LocalCodexHome(context.Context, db.Bot) (string, bool) { return "", false }
func (h fakeHost) LastWarmCompactAt(context.Context, ports.BotID) (*time.Time, error) {
	return nil, nil
}
func (h fakeHost) EmitMessageAdded(_ context.Context, bot ports.BotID, m db.Message) {
	h.add("message %s %s", bot, m.Role)
}
func (h fakeHost) EmitTurn(_ context.Context, turn ports.TurnID) { h.add("turn %s", turn) }
func (h fakeHost) ScheduleFlushQueued(bot ports.BotID)           { h.add("flush %s", bot) }
func (h fakeHost) EmitBotStatus(_ context.Context, bot ports.BotID) {
	h.add("status %s", bot)
}
func (h fakeHost) Emit(_ context.Context, event string, data map[string]any) {
	h.add("%s %v", event, data["why"])
}
func (h fakeHost) ObservePermissionNotification(_ context.Context, run db.Run, _ time.Time) error {
	h.add("permission %s", run.ID)
	return nil
}
func (h fakeHost) AfterTurnEnd(_ context.Context, _ hookrecv.HookBody, run *string, turn string) error {
	h.add("after_turn_end %s %s", deref(run), turn)
	return nil
}
func (h fakeHost) CheckClaimCollision(_ context.Context, ask ClaimAsk) error {
	h.add("collision %s %s", ask.Caller, ask.Child)
	return nil
}
func (h fakeHost) TranscriptAllowed(_ context.Context, _ db.Bot, path string) bool {
	return strings.HasPrefix(path, "/ok/") || h.dir != "" && strings.HasPrefix(path, h.dir)
}
func (h fakeHost) AdmittedHostFence(context.Context, db.Bot) *ports.HostFence {
	return &ports.HostFence{}
}
func (h fakeHost) TargetEpoch(context.Context, ports.HostFence) (int64, bool) {
	if h.epoch == nil {
		return 0, false
	}
	return *h.epoch, true
}
func (h fakeHost) MarkClaudeLimitHit(_ context.Context, bot db.Bot, _ string) error {
	if h.unreadable {
		h.add("owe %s", bot.ID)
		return nil
	}
	h.add("limit %s", bot.ID)
	return nil
}
func (h fakeHost) MarkAgyLimitHit(_ context.Context, bot db.Bot, _ string) error {
	if h.unreadable {
		h.add("owe %s", bot.ID)
		return nil
	}
	h.add("limit %s", bot.ID)
	return nil
}
func (h fakeHost) MarkMuseLimitHit(_ context.Context, bot db.Bot, line string) error {
	h.add("muse_limit %s %s", bot.ID, line)
	return nil
}
func (h fakeHost) SettleOwedDeliveries(context.Context, ports.BotID) error {
	h.add("owed")
	return nil
}
func (h fakeHost) ContextLost(_ context.Context, bot db.Bot, reason string, expected *string) error {
	h.add("context_lost %s %s %s", bot.ID, reason, deref(expected))
	return nil
}
func (h fakeHost) RetireContextLost(_ context.Context, _ ports.BotID, session string) {
	h.add("retire_lost %s", session)
}
func (h fakeHost) PokeResumeNudge(bot ports.BotID) { h.add("nudge %s", bot) }
func (h fakeHost) AfterAPIStopFailure(_ ports.BotID, run ports.RunID) {
	h.add("api_failure %s", run)
}
func (h fakeHost) ScheduleDeferredPass(host string)                         { h.add("deferred %s", host) }
func (h fakeHost) AdoptStatuslineModel(context.Context, db.Run, any)        {}
func (h fakeHost) HostTools(context.Context) map[string]tools.HostTools     { return nil }
func (h fakeHost) IdentityForRun(db.Bot, *db.Run) *string                   { return h.identity }
func (h fakeHost) SetQuota(_ context.Context, _, key string, _ quota.Quota) { h.add("quota %s", key) }
func (h fakeHost) AgyContextWindow(context.Context) uint64                  { return 1_000_000 }
func (h fakeHost) ResolveQuotaBase(_ context.Context, host, kind string, identity *string) (string, error) {
	return quota.ResolveQuotaBase(h.ids, host, kind, identity)
}

type fakeInterrupts struct {
	*calls
	locks   *portstest.FakeBotLock
	prompts map[ports.TurnID]string
	echo    bool
}

func (f *fakeInterrupts) RememberPrompt(_ ports.BotID, _ ports.RunID, turn ports.TurnID, id string) {
	f.prompts[turn] = id
}
func (f *fakeInterrupts) PromptOfTurn(_ ports.BotID, _ ports.RunID, turn ports.TurnID) (string, bool) {
	id, ok := f.prompts[turn]
	return id, ok
}
func (f *fakeInterrupts) TerminalInterruptedLocked(_ context.Context, bot db.Bot, _ db.Run, turn db.Turn, fromUser bool) error {
	if g, free := f.locks.TryLockBot(ports.BotID(bot.ID)); free {
		g.Unlock()
		return errors.New("the bot lock is not held")
	}
	f.add("interrupted %s %v", turn.ID, fromUser)
	return nil
}
func (f *fakeInterrupts) SettleInterruptEchoLocked(context.Context, ports.BotID, ports.RunID, stop.FailureEvidence, *db.Turn) (bool, error) {
	return f.echo, nil
}
func (f *fakeInterrupts) SettleLocked(_ context.Context, _ ports.BotID, ev stop.Evidence) error {
	f.add("settle %v", ev == stop.EvidenceEcho)
	return nil
}

type fakeTurnClose struct{ *calls }

func (f fakeTurnClose) PortMode() ports.Mode { return ports.ModeReplay }
func (f fakeTurnClose) TurnCloseFence(context.Context, ports.BotID) (*ports.HostFence, error) {
	return nil, errUnused
}
func (f fakeTurnClose) TurnCloseAuthFailure(_ context.Context, bot ports.BotID, _ *ports.HostFence) error {
	f.add("auth %s", bot)
	return nil
}
func (f fakeTurnClose) TurnCloseOK(_ context.Context, bot ports.BotID, _ *ports.HostFence) error {
	f.add("login_ok %s", bot)
	return nil
}
func (f fakeTurnClose) TurnCloseClearLimit(_ context.Context, bot ports.BotID) error {
	f.add("codex_limit %s", bot)
	return nil
}

type noWindows struct{}

func (noWindows) WindowOpen(string) bool { return false }
func (noWindows) EchoOpen(string) bool   { return false }
func (noWindows) RetainRuns([]string)    {}

type oneSession struct{}

func (oneSession) SessionForHost(context.Context, ports.HostID) (ports.SessionID, bool) {
	return "s", true
}

type env struct {
	t     *testing.T
	p     *Processor
	raw   *sql.DB
	log   *calls
	ints  *fakeInterrupts
	locks *portstest.FakeBotLock
	host  *fakeHost
}

var (
	templateOnce sync.Once
	template     []byte
)

func buildTemplate(t *testing.T) []byte {
	t.Helper()
	live, _ := testdb.Fresh(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
 ('c','p','c','claude','h1','1'), ('g','p','g','agy','h2','2'), ('o','p','o','claude','h3','3'),
 ('x','p','x','codex','h4','4'), ('k','p','k','grok','h5','5');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('cc','c','t'), ('cg','g','t'), ('co','o','t'), ('cx','x','t'), ('ck','k','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES
 ('rc','c','running','working','2026-09-16T00:00:00.000Z'), ('rg','g','running','working','2026-09-16T00:00:00.000Z'),
 ('ro','o','running','idle','2026-09-16T00:00:00.000Z'), ('rx','x','running','working','2026-09-16T00:00:00.000Z'),
 ('rk','k','running','working','2026-09-16T00:00:00.000Z');
`)
	path := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + path + "'"); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func setup(t *testing.T) env {
	t.Helper()
	templateOnce.Do(func() { template = buildTemplate(t) })
	live := t.TempDir()
	path := filepath.Join(t.TempDir(), db.FileName)
	if err := errors.Join(os.WriteFile(path, template, 0o600), os.WriteFile(db.Path(live), template, 0o600)); err != nil {
		t.Fatal(err)
	}
	shadow, err := db.OpenShadowRW(path, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shadow.Close() })
	store, err := db.NewCoreStore(shadow)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	log := &calls{}
	locks := portstest.NewFakeBotLock()
	clock := portstest.NewFakeClock(1_790_000_000_000)
	ints := &fakeInterrupts{calls: log, locks: locks, prompts: map[ports.TurnID]string{}}
	host := &fakeHost{calls: log}
	compactions := statusline.NewCompactions()
	p := New(Deps{
		DB: store, Clock: clock, Files: localfs.New(), Locks: locks, Sink: &portstest.FakeEventSink{},
		Host: host, Interrupts: ints, TurnClose: fakeTurnClose{log},
		Compacting: compacting.New(), Paused: sessionpaused.New(), AgyBusy: agybusy.New(store, clock, nil),
		Relays: agentrelay.New(clock), CacheClock: cacheclock.New(noWindows{}, clock),
		AgyCompactions: compactions, Sessions: oneSession{},
	})
	return env{t: t, p: p, raw: raw, log: log, ints: ints, locks: locks, host: host}
}

func (e env) sql(query string, args ...any) {
	e.t.Helper()
	if _, err := e.raw.Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) one(query string, args ...any) string {
	e.t.Helper()
	var s sql.NullString
	if err := e.raw.QueryRow(query, args...).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s.String
}

func body(t *testing.T, bot, provider, payload string) hookrecv.HookBody {
	t.Helper()
	v, err := serdejson.DecodeAny(payload)
	if err != nil {
		t.Fatal(err)
	}
	return hookrecv.HookBody{BotID: bot, Provider: provider, Payload: v}
}

func (e env) send(bot, provider, payload string) {
	e.t.Helper()
	if err := e.p.Process(ctx, body(e.t, bot, provider, payload)); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) turn(id, run, conv, origin, prompt string) {
	e.t.Helper()
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, prompt_text, delivery, delivery_verified, delivered_at, created_at)
VALUES (?,?,?,?,'in_flight',?,'ok',0,'2026-09-16T00:00:01.000Z','2026-09-16T00:00:01.000Z')`, id, conv, run, origin, prompt)
}

func (e env) status(turn string) string {
	return e.one("SELECT status FROM turns WHERE id=?", turn)
}

func (e env) verified(turn string) string {
	return e.one("SELECT delivery_verified FROM turns WHERE id=?", turn)
}

func (e env) count(call string) (n int) {
	for _, c := range e.log.all() {
		if c == call {
			n++
		}
	}
	return n
}

func TestAnInterruptClosesOnlyTheTurnThatOwnsItsPrompt(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	esc := `{"hook_event_name":"Interrupt","prompt_id":"p1","source":"user"}`
	e.send("c", "claude", esc)
	e.ints.prompts["t1"] = "p2"
	e.send("c", "claude", esc)
	e.send("c", "claude", `{"hook_event_name":"Interrupt","prompt_id":"p2","source":"user","agent_id":"sub"}`)
	if e.log.has("interrupted t1 true") {
		t.Fatal("closed a turn it does not own", e.log.all())
	}
	e.send("c", "claude", `{"hook_event_name":"Interrupt","prompt_id":"p2","source":"user"}`)
	for _, want := range []string{"interrupted t1 true", "turn t1", "after_turn_end rc t1"} {
		if !e.log.has(want) {
			t.Fatal("missing", want, e.log.all())
		}
	}
}

func TestAStopFailureFailsTheTurnOnceWithANoteAndNudgesOnlyApiErrors(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	failure := `{"hook_event_name":"StopFailure","session_id":"s1","prompt_id":"p1","error":"server_error","transcript_path":"/etc/passwd"}`
	e.send("c", "claude", failure)
	e.send("c", "claude", failure)
	if e.status("t1") != "failed" || e.count("api_failure rc") != 1 || e.count("after_turn_end rc t1") != 1 || e.log.has("limit c") {
		t.Fatal(e.status("t1"), e.log.all())
	}
	if n := e.one("SELECT COUNT(*) FROM messages WHERE turn_id='t1' AND role='system'"); n != "1" {
		t.Fatal("notes", n)
	}
	if got := e.one("SELECT native_session_id || '|' || COALESCE(transcript_path,'') FROM runs WHERE id='rc'"); got != "s1|" {
		t.Fatal("run", got)
	}
}

func TestAPermanentOrQuotaFailureIsNeverNudgedAndOnlyExhaustionMarksTheLimit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","prompt_id":"p1","error":"billing_error"}`)
	e.turn("t2", "rc", "cc", "web", "y")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","prompt_id":"p2","error":"rate_limit","last_assistant_message":"You've hit your session limit · resets 3pm"}`)
	if e.status("t1") != "failed" || e.status("t2") != "failed" || e.count("limit c") != 1 || e.log.has("api_failure rc") {
		t.Fatal(e.status("t1"), e.status("t2"), e.log.all())
	}
}

func museFailureTurn(t *testing.T, e env, model string, payload map[string]any) string {
	t.Helper()
	e.museSetup()
	if model != "" {
		e.sql("UPDATE bots SET model=? WHERE id='c'", model)
	}
	at := e.real(3 * time.Second)
	e.museEvent(museSubmit(museTurnOne, "x"), at)
	turn := e.inFlightIn("rc")
	if turn == "" {
		t.Fatal("submit did not open a turn", e.log.all())
	}
	payload["session_id"] = museSessionID
	payload["turn_id"] = museTurnOne
	e.museEvent(payload, e.real(0))
	return turn
}

func TestMuseAPIBot402FailureGetsBillingNoteWithoutLoginFlagOrPlanLimit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	turn := museFailureTurn(t, e, "muse-ember-1.1-api", map[string]any{
		"hook_event_name": "StopFailure",
		"error_details":   "API Error: 402 Payment Required for api key",
	})
	if e.status(turn) != "failed" {
		t.Fatal(e.status(turn), e.log.all())
	}
	note := e.one("SELECT content FROM messages WHERE turn_id=? AND role='system'", turn)
	if !strings.Contains(note, muse.APIBillingProblemMessage) {
		t.Fatalf("note must carry the billing message, got %q", note)
	}
	if e.log.has("auth c") || e.log.has("limit c") {
		t.Fatalf("api bot must not flag login or the plan limit: %v", e.log.all())
	}
}

func TestMusePlanBotFailuresAreUnchangedByBillingText(t *testing.T) {
	t.Parallel()
	e := setup(t)
	turn := museFailureTurn(t, e, "muse-ember-1.1", map[string]any{
		"hook_event_name":        "StopFailure",
		"error":                  "not logged in; run muse login",
		"last_assistant_message": "not logged in: run `muse login` first",
		"error_details":          "invalid api key",
		"transcript_path":        nil,
		"stop_hook_active":       false,
	})
	if e.status(turn) != "failed" || !e.log.has("auth c") {
		t.Fatal(e.status(turn), e.log.all())
	}
	note := e.one("SELECT content FROM messages WHERE turn_id=? AND role='system'", turn)
	if strings.Contains(note, muse.APIBillingProblemMessage) {
		t.Fatalf("plan bot note must not carry the billing message, got %q", note)
	}
}

func TestAnInterruptEchoIsNotAFailure(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	e.ints.echo = true
	e.send("c", "claude", `{"hook_event_name":"StopFailure","prompt_id":"p1","error":"server_error"}`)
	if e.status("t1") != "in_flight" || e.log.has("after_turn_end rc t1") {
		t.Fatal(e.status("t1"), e.log.all())
	}
}

func TestAHandedOffProjectIsIgnoredAndAnUnreadableLookupRecordsOnlyTheLimit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	quotaFailure := `{"hook_event_name":"StopFailure","prompt_id":"p1","error":"rate_limit","last_assistant_message":"You've hit your session limit · resets 3pm"}`
	e.sql("UPDATE projects SET handed_off_to='mac'")
	e.send("c", "claude", quotaFailure)
	if e.status("t1") != "in_flight" || len(e.log.all()) != 0 {
		t.Fatal(e.status("t1"), e.log.all())
	}
	e.sql("ALTER TABLE projects RENAME COLUMN handed_off_to TO gone")
	if err := e.p.Process(ctx, body(t, "c", "claude", quotaFailure)); err == nil {
		t.Fatal("the inbox must retry")
	}
	if e.status("t1") != "in_flight" || !slices.Equal(e.log.all(), []string{"limit c"}) {
		t.Fatal(e.status("t1"), e.log.all())
	}
}

func TestAPreviousGenerationsHookIsFenced(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	e.sql("INSERT INTO runs (id, bot_id, state, started_at, native_session_id) VALUES ('old','c','exited','2026-09-15T00:00:00.000Z','gone')")
	stale := body(t, "c", "claude", `{"hook_event_name":"StopFailure","session_id":"gone","prompt_id":"p1","error":"server_error"}`)
	old := "old"
	stale.RunID = &old
	if err := e.p.Process(ctx, stale); err != nil {
		t.Fatal(err)
	}
	now := int64(2)
	e.host.epoch = &now
	e.sql("UPDATE runs SET host_generation=1 WHERE id='rc'")
	e.send("c", "claude", `{"hook_event_name":"StopFailure","prompt_id":"p1","error":"server_error"}`)
	fenced := 0
	for _, c := range e.log.all() {
		if strings.HasPrefix(c, "hook_fenced ") {
			fenced++
		}
	}
	if e.status("t1") != "in_flight" || fenced != 2 || !e.log.has("hook_fenced host_generation") {
		t.Fatal(e.status("t1"), e.log.all())
	}
}

func TestToolUseAfterDeliveryVerifiesTheTurnOnce(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rc", "cc", "web", "x")
	use := `{"hook_event_name":"PostToolUse","tool_name":"Bash"}`
	e.send("c", "claude", use)
	e.send("c", "claude", use)
	if e.verified("t1") != "1" || e.count("turn t1") != 1 {
		t.Fatal(e.verified("t1"), e.log.all())
	}
}

func TestAgyPreInvocationVerifiesOnlyOneExactMatch(t *testing.T) {
	t.Parallel()
	pre := func(t *testing.T, e env, input string) {
		b := body(t, "g", "agy", `{"hookEventName":"PreInvocation","conversationId":"a","lastUserInput":`+input+`}`)
		at, run := "2026-09-16T00:00:02.000Z", "rg"
		b.ReceivedAt, b.RunID = &at, &run
		for range 2 {
			if err := e.p.Process(ctx, b); err != nil {
				t.Fatal(err)
			}
		}
	}
	e := setup(t)
	e.turn("t1", "rg", "cg", "web", "line one\nline two")
	pre(t, e, `"line one"`)
	if e.verified("t1") != "0" {
		t.Fatal("a substring is not proof")
	}
	pre(t, e, `"  line one\r\nline two "`)
	if e.verified("t1") != "1" || e.count("turn t1") != 1 {
		t.Fatal(e.verified("t1"), e.log.all())
	}
	e = setup(t)
	e.turn("t1", "rg", "cg", "external", "same")
	pre(t, e, `"same"`)
	if e.verified("t1") != "0" {
		t.Fatal("external turns are not ours to verify")
	}
}

func TestAResumedSessionIsVerifiedOrReportedLost(t *testing.T) {
	t.Parallel()
	start := func(session string) string {
		return `{"hook_event_name":"SessionStart","session_id":"` + session + `","source":"resume"}`
	}
	e := setup(t)
	e.sql("UPDATE runs SET resume_session_id='want' WHERE id='rc'")
	e.send("c", "codex", start("other"))
	if got := e.one("SELECT resume_session_id FROM runs WHERE id='rc'"); got != "want" {
		t.Fatal("another provider claimed the session", got)
	}
	e.send("c", "claude", start("other"))
	if got := e.one("SELECT resume_outcome FROM runs WHERE id='rc'"); got != "mismatch" || !e.log.has("context_lost c resume_mismatch want") {
		t.Fatal(got, e.log.all())
	}
	e = setup(t)
	e.sql("UPDATE runs SET resume_session_id='want' WHERE id='rc'")
	e.send("c", "claude", start("want"))
	if got := e.one("SELECT resume_outcome FROM runs WHERE id='rc'"); got != "verified" || !e.log.has("retire_lost want") || !e.log.has("flush c") || !e.log.has("nudge c") {
		t.Fatal(got, e.log.all())
	}
}

func TestOnlyAFreshPermissionNotificationOfThisRunIsObserved(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql("UPDATE runs SET native_session_id='s1' WHERE id='rc'")
	b := body(t, "c", "claude", `{"hook_event_name":"Notification","notification_type":"permission_prompt","session_id":"s1"}`)
	run := "rc"
	b.RunID = &run
	for _, age := range []time.Duration{121 * time.Second, -121 * time.Second, 120 * time.Second} {
		at := e.p.Clock.Now().Add(-age).UTC().Format(time.RFC3339Nano)
		b.ReceivedAt = &at
		if err := e.p.Process(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	if e.count("permission rc") != 1 {
		t.Fatal(e.log.all())
	}
}

func TestStatusLineCompactionAndSubagentEventsLandOnTheRun(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.send("c", "claude", `{"hook_event_name":"StatusLine","status_line":" 5h:80% ","session_id":"s9","model":{"id":"m"}}`)
	if got := e.one("SELECT status_line || '|' || native_session_id || '|' || status_json FROM runs WHERE id='rc'"); got != `5h:80%|s9|{"model":{"id":"m"},"session_id":"s9"}` {
		t.Fatal(got)
	}
	e.send("c", "claude", `{"hook_event_name":"PreCompact"}`)
	e.send("c", "claude", `{"hook_event_name":"PreCompact","agent_id":"sub"}`)
	e.send("c", "claude", `{"hook_event_name":"PostCompact"}`)
	if e.count("status c") != 3 {
		t.Fatal(e.log.all())
	}
	e.send("c", "claude", `{"hook_event_name":"SubagentStart","agent_id":"a1","agent_type":"x"}`)
	if got := e.one("SELECT json_extract(subagent_json,'$.event') || json_extract(subagent_json,'$.agent_id') FROM runs WHERE id='rc'"); got != "starta1" {
		t.Fatal(got)
	}
}

func TestAStatusLineQuotaWaitsUntilTheHostsIdentitiesAreKnown(t *testing.T) {
	t.Parallel()
	e := setup(t)
	cc0, cc1 := "cc0", "cc1"
	line := `{"hook_event_name":"StatusLine","status_line":"x","rate_limits":{"seven_day":{"used_percentage":17}}}`
	keys := func() (out []string) {
		for _, c := range e.log.all() {
			if key, ok := strings.CutPrefix(c, "quota "); ok {
				out = append(out, key)
			}
		}
		return out
	}
	e.host.identity = &cc0
	e.send("c", "claude", line)
	if got := keys(); len(got) != 0 {
		t.Fatalf("a reading was filed under a guessed account: %v", got)
	}
	e.host.identity = nil
	e.send("c", "claude", line)
	e.host.ids = hostIDs{detected: true, byName: map[string]quota.IdentityCfg{
		"cc0": {Name: "cc0", Kind: "claude"},
		"cc1": {Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/x"}},
	}}
	e.host.identity = &cc0
	e.send("c", "claude", line)
	e.host.identity = &cc1
	e.send("c", "claude", line)
	if got := strings.Join(keys(), ","); got != "claude,claude,claude:cc1" {
		t.Fatal(got)
	}
}

func TestAnAgyPermissionDialogBlocksTheRunUntilItIsAnswered(t *testing.T) {
	t.Parallel()
	e := setup(t)
	state := func(pending bool) {
		e.send("g", "agy", fmt.Sprintf(`{"hookEventName":"State","agentState":"working","conversationId":"a","toolConfirmationPending":%v}`, pending))
	}
	state(true)
	if got := e.one("SELECT agent_status FROM runs WHERE id='rg'"); got != "blocked" {
		t.Fatal(got)
	}
	e.sql("UPDATE runs SET status_json=NULL WHERE id='rg'")
	state(false)
	if got := e.one("SELECT agent_status || '|' || native_session_id FROM runs WHERE id='rg'"); got != "working|a" || !e.log.has("flush g") {
		t.Fatal(got, e.log.all())
	}
}

func TestARelayAnnounceThatArrivesAfterTheEchoAttributesIt(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "ro", "co", "external", "please review")
	at := e.p.Clock.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('m1','co','t1','user','please review','hook',?)", at)
	e.send("c", "claude", `{"hook_event_name":"`+hookrecv.RelayAnnounceEvent+`","to_bot_id":"o","to_run_id":"ro","delivery_id":"d1","text":"please review"}`)
	if got := e.one("SELECT relay_from FROM messages WHERE id='m1'"); got != "c" || !e.log.has("message o user") {
		t.Fatal(got, e.log.all())
	}
}

func TestProcessWaitsForTheBotLockButAClaimCollisionDoesNot(t *testing.T) {
	t.Parallel()
	e := setup(t)
	guard, err := e.locks.LockBot(ctx, "c")
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := e.p.Process(short, body(t, "c", "claude", `{"hook_event_name":"PreCompact"}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("processed without the lock", err)
	}
	collision := body(t, "c", "claude", `{"hook_event_name":"`+hookrecv.ClaimCollisionEvent+`","title":"x","child":"k"}`)
	if err := e.p.Process(ctx, collision); err != nil || !e.log.has("collision c k") {
		t.Fatal(err, e.log.all())
	}
	if err := e.p.ProcessLocked(ctx, guard, body(t, "o", "claude", `{"hook_event_name":"PreCompact"}`)); err == nil {
		t.Fatal("another bot's guard was accepted")
	}
	if err := e.p.ProcessLocked(ctx, guard, body(t, "c", "claude", `{"hook_event_name":"PreCompact"}`)); err != nil || !e.log.has("status c") {
		t.Fatal(err, e.log.all())
	}
	guard.Unlock()
	if err := e.p.ProcessLocked(ctx, guard, body(t, "c", "claude", `{"hook_event_name":"PreCompact"}`)); err == nil {
		t.Fatal("a released guard was accepted")
	}
}

func submitBody(t *testing.T, prompt, promptID string) hookrecv.HookBody {
	return body(t, "c", "claude", `{"hook_event_name":"UserPromptSubmit","prompt":"`+prompt+`","prompt_id":"`+promptID+`"}`)
}

func (e env) turns() string { return e.one("SELECT COUNT(*) FROM turns") }

func TestATerminalPromptOpensOneExternalTurnAndRemembersItsPromptID(t *testing.T) {
	t.Parallel()
	e := setup(t)
	b := submitBody(t, "跑測試", "p1")
	event := "ev1"
	for range 2 {
		if err := e.p.ProcessFor(ctx, b, &event); err != nil {
			t.Fatal(err)
		}
	}
	turn := e.one("SELECT id FROM turns WHERE origin='external' AND status='in_flight' AND claude_submit_event_id='ev1'")
	if e.turns() != "1" || e.one("SELECT content FROM messages WHERE turn_id=? AND role='user'", turn) != "跑測試" {
		t.Fatal(e.turns())
	}
	if e.ints.prompts[ports.TurnID(turn)] != "p1" || e.count("progress rc") != 1 || e.count("turn "+turn) != 1 || e.count("message c user") != 1 {
		t.Fatal(e.ints.prompts, e.log.all())
	}
}

func TestASubmitOpensNothingWhenItIsNotAPersonsFreshPrompt(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.send("c", "claude", `{"hook_event_name":"UserPromptSubmit","prompt":"/compact"}`)
	e.send("c", "claude", `{"hook_event_name":"UserPromptSubmit","prompt":"x","agent_id":"sub"}`)
	e.host.moved = true
	e.send("c", "claude", `{"hook_event_name":"UserPromptSubmit","prompt":"x"}`)
	e.host.moved = false
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, native_turn_id, created_at, completed_at)
VALUES ('done','cc','rc','web','completed','p1','2026-09-16T00:00:01.000Z','2026-09-16T00:00:09.000Z')`)
	late := submitBody(t, "x", "p1")
	at := "2026-09-16T00:00:05.000Z"
	late.ReceivedAt = &at
	if err := e.p.Process(ctx, late); err != nil {
		t.Fatal(err)
	}
	if e.turns() != "1" || e.log.has("progress rc") {
		t.Fatal(e.turns(), e.log.all())
	}
}

func TestASteeredSupplementMovesToTheTurnClaudeRunsItIn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, created_at, completed_at)
VALUES ('done','cc','rc','web','completed','2026-09-16T00:00:01.000Z','2026-09-16T00:00:09.000Z')`)
	e.sql("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, sent_via, created_at) VALUES ('m1','cc','done','user','也看一下 log','web','supplement','2026-09-16T00:00:05.000Z')")
	e.sql("INSERT INTO codex_steers (bot_id, client_request_id, turn_id, text_hash, delivery, message_id, created_at) VALUES ('c','r','done','h','ok','m1','t')")
	b := submitBody(t, "也看一下 log", "p2")
	at := "2026-09-16T00:00:10.000Z"
	b.ReceivedAt = &at
	if err := e.p.Process(ctx, b); err != nil {
		t.Fatal(err)
	}
	if got := e.one("SELECT t.origin || (SELECT COUNT(*) FROM messages WHERE role='user') FROM messages m JOIN turns t ON t.id=m.turn_id WHERE m.id='m1'"); got != "external1" {
		t.Fatal(got)
	}
}

func TestAnAgyStopThatIsNotFullyIdleKeepsTheReplyAndTheTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.turn("t1", "rg", "cg", "web", "第一件事")
	b := body(t, "g", "agy", `{"hookEventName":"Stop","fullyIdle":false,"lastUserMessage":"第一件事","lastAssistantMessage":"先做一半"}`)
	event := "ev1"
	for range 2 {
		if err := e.p.ProcessFor(ctx, b, &event); err != nil {
			t.Fatal(err)
		}
	}
	if e.status("t1") != "in_flight" || e.one("SELECT group_concat(content) FROM messages WHERE turn_id='t1' AND role='assistant'") != "先做一半" {
		t.Fatal(e.status("t1"), e.log.all())
	}
	if e.count("message g assistant") != 1 || !e.log.has("flush g") {
		t.Fatal(e.log.all())
	}
}

func TestAnAgyStopForAnEarlierTurnIsKeptOnThatTurn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.sql(`INSERT INTO turns (id, conversation_id, run_id, origin, status, prompt_text, created_at, completed_at)
VALUES ('old','cg','rg','web','completed_fallback','第一件事','2026-09-16T00:00:00.500Z','2026-09-16T00:00:00.900Z')`)
	e.turn("t1", "rg", "cg", "web", "完全不同的第二件事")
	e.send("g", "agy", `{"hookEventName":"Stop","fullyIdle":false,"lastUserMessage":"第一件事","lastAssistantMessage":"遲到的回覆"}`)
	if got := e.one("SELECT turn_id FROM messages WHERE content='遲到的回覆'"); got != "old" {
		t.Fatal(got)
	}
}
