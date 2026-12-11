package surveydismiss

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const fixtures = "../../../../crates/am-lifecycle/src/lifecycle/fixtures/"

const seed = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');`

const survey = `
 ● How is Claude doing this session? (optional)
   1: Bad    2: Fine   3: Good   0: Dismiss

 > │
`

const permission = `
 ⏺ Bash(rm -rf ./target/debug)
 ╭──────────────────────────────────────╮
 │  Do you want to proceed?             │
 │  ❯ 1. Yes                            │
 │    2. No, and tell Claude what to do │
 ╰──────────────────────────────────────╯
`

const idleClaude = "────────────────────\n❯\n────────────────────\n  15m2dg | agents-manager | Opus 5 31% | 5h:96%\n"

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(fixtures + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type fakeHerdr struct {
	mu       sync.Mutex
	screens  map[string]string
	revision map[string]uint64
	failRead bool
	truncate bool
	reads    int
	keys     [][]string
	onKeys   func(keys []string)
	onRead   func(n int)
}

func (h *fakeHerdr) set(pane, text string) {
	h.mu.Lock()
	h.screens[pane] = text
	h.mu.Unlock()
}

func (h *fakeHerdr) pressed() [][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([][]string(nil), h.keys...)
}

type fakeClient struct {
	h      *fakeHerdr
	socket string
}

func (c fakeClient) PaneRead(_ context.Context, pane, source string, _ uint32) (herdr.PaneRead, error) {
	c.h.mu.Lock()
	if c.h.failRead {
		c.h.mu.Unlock()
		return herdr.PaneRead{}, errors.New("refused")
	}
	c.h.reads++
	r := herdr.PaneRead{PaneID: pane, Source: source, Format: "plain", Text: c.h.screens[pane], Revision: c.h.revision[pane], Truncated: c.h.truncate}
	n, on := c.h.reads, c.h.onRead
	c.h.mu.Unlock()
	if on != nil {
		on(n)
	}
	return r, nil
}

func (c fakeClient) PaneSendKeys(_ context.Context, _ string, keys []string) error {
	c.h.mu.Lock()
	c.h.keys = append(c.h.keys, keys)
	on := c.h.onKeys
	c.h.mu.Unlock()
	if on != nil {
		on(keys)
	}
	return nil
}

func (c fakeClient) SocketPath() string { return c.socket }

type fakeRoutes struct{ h *fakeHerdr }

func (r fakeRoutes) SessionForRun(_ context.Context, run db.Run) (string, bool) {
	if run.HerdrSession != nil && *run.HerdrSession != "" {
		return *run.HerdrSession, true
	}
	return "default", true
}

func (r fakeRoutes) ClientForSession(_ context.Context, host, session string) (Client, bool) {
	return fakeClient{h: r.h, socket: "/tmp/herdr-" + host + "-" + session + ".sock"}, true
}

type rig struct {
	t      *testing.T
	ctx    context.Context
	store  *db.CoreStore
	raw    *sql.DB
	herdr  *fakeHerdr
	s      *Dismisser
	run    db.Run
	pane   string
	mu     sync.Mutex
	hooks  map[string]func()
	giveUp map[string]bool
}

func newRig(t *testing.T) *rig {
	t.Helper()
	store, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { raw.Close() })
	g := &rig{t: t, ctx: context.Background(), store: store, raw: raw, herdr: &fakeHerdr{screens: map[string]string{}, revision: map[string]uint64{}},
		hooks: map[string]func(){}, giveUp: map[string]bool{}}
	g.s, err = New(Deps{
		Store:  store,
		Routes: fakeRoutes{g.herdr},
		FirstGiveUp: func(runID, reason string) bool {
			g.mu.Lock()
			defer g.mu.Unlock()
			k := runID + "\x00" + reason
			if g.giveUp[k] {
				return false
			}
			g.giveUp[k] = true
			return true
		},
		Sleep: func(context.Context, time.Duration) {},
		Race: func(_ context.Context, point, runID string) {
			g.mu.Lock()
			fn := g.hooks[point+"\x00"+runID]
			delete(g.hooks, point+"\x00"+runID)
			g.mu.Unlock()
			if fn != nil {
				fn()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('survey','p','survey','claude','h','t')")
	id := g.fakeRun("survey")
	g.run = g.load(id)
	g.pane = *g.run.PaneID
	g.herdr.set(g.pane, fixture(t, "claude-2.1.281-feedback-survey.txt"))
	return g
}

func (g *rig) exec(q string, args ...any) {
	g.t.Helper()
	if _, err := g.raw.Exec(q, args...); err != nil {
		g.t.Fatal(q, err)
	}
}

func (g *rig) fakeRun(bot string) string {
	id := db.NewULID()
	g.exec("INSERT INTO runs (id, bot_id, state, agent_status, workspace_id, pane_id, agent_name, herdr_session, started_at) VALUES (?,?,'running','idle','ws-1',?, 'agent', 'test', ?)",
		id, bot, "pane-"+bot, db.Now())
	return id
}

func (g *rig) load(id string) db.Run {
	g.t.Helper()
	var run *db.Run
	if err := g.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](g.ctx, q, id)
		return err
	}); err != nil || run == nil {
		g.t.Fatal(id, err)
	}
	return *run
}

func (g *rig) arm(point string, fn func()) {
	g.mu.Lock()
	g.hooks[point+"\x00"+g.run.ID] = fn
	g.mu.Unlock()
}

func (g *rig) dismiss() bool { return g.s.DismissIfSurvey(g.ctx, g.run) }

func (g *rig) hasFingerprint() bool {
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	_, ok := g.s.fingerprints[g.run.ID]
	return ok
}

func keys(ks ...string) [][]string {
	out := make([][]string, len(ks))
	for i, k := range ks {
		out[i] = []string{k}
	}
	return out
}

func eqKeys(t *testing.T, got, want [][]string) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("keys %q want %q", got, want)
	}
}

func TestAnEndedRunsSurveyDedupeRecordIsDropped(t *testing.T) {
	g := newRig(t)
	g.s.put("survey-gone", tuiprompts.SurveyFingerprintState{Fingerprint: 3})
	g.s.put("survey-kept", tuiprompts.SurveyFingerprintState{Fingerprint: 4})
	g.s.RetainRuns([]string{"survey-kept"})
	_, gone := g.s.fingerprints["survey-gone"]
	_, kept := g.s.fingerprints["survey-kept"]
	if gone || !kept {
		t.Fatal(gone, kept)
	}
}

func TestAReplacedDialogReceivesNoSurveyZero(t *testing.T) {
	g := newRig(t)
	g.arm("survey_before_first_key", func() { g.herdr.set(g.pane, permission) })
	if g.dismiss() {
		t.Fatal("dismissed")
	}
	eqKeys(t, g.herdr.pressed(), nil)
	if g.hasFingerprint() {
		t.Fatal("uncertain screen must re-arm dedupe")
	}
}

func TestARevisionChangeWithIdenticalSurveyTextStillReceivesZero(t *testing.T) {
	g := newRig(t)
	g.arm("survey_before_first_key", func() { g.herdr.mu.Lock(); g.herdr.revision[g.pane]++; g.herdr.mu.Unlock() })
	if !g.dismiss() {
		t.Fatal("not dismissed")
	}
	if got := g.herdr.pressed(); len(got) == 0 || !reflect.DeepEqual(got[0], []string{"0"}) {
		t.Fatal(got)
	}
}

func TestASurveyIsDismissedWhenHerdrReportsRevisionZero(t *testing.T) {
	g := newRig(t)
	if !g.dismiss() {
		t.Fatal("not dismissed")
	}
	eqKeys(t, g.herdr.pressed(), keys("0", "enter"))
	if g.dismiss() || len(g.herdr.pressed()) != 2 {
		t.Fatal("the same frame is pressed once")
	}
	if g.s.d.FirstGiveUp(g.run.ID, ReasonKeyNotTaken) {
		t.Fatal("the unchanged survey must register the one-time give-up warning")
	}
	if g.dismiss() || len(g.herdr.pressed()) != 2 {
		t.Fatal("the same frame is not retried after warning")
	}
}

func TestAZeroRevisionSurveyWhoseTextChangesBetweenReadsReceivesNoKey(t *testing.T) {
	g := newRig(t)
	g.arm("survey_before_first_key", func() { g.herdr.set(g.pane, permission) })
	if g.dismiss() || len(g.herdr.pressed()) != 0 || g.hasFingerprint() {
		t.Fatal("a dialog that replaced the survey receives no stale 0 and re-arms dedupe")
	}
}

func TestAZeroRevisionScreenThatIsNotASurveyReceivesNoKey(t *testing.T) {
	g := newRig(t)
	g.herdr.set(g.pane, permission)
	if g.dismiss() || len(g.herdr.pressed()) != 0 {
		t.Fatal("no key")
	}
}

func TestASecondSurveyInTheSameRunIsDismissedAgainWithZeroRevision(t *testing.T) {
	g := newRig(t)
	g.arm("survey_after_zero", func() { g.herdr.set(g.pane, idleClaude) })
	if !g.dismiss() {
		t.Fatal("first")
	}
	eqKeys(t, g.herdr.pressed(), keys("0"))
	if g.dismiss() {
		t.Fatal("idle screen")
	}
	g.herdr.set(g.pane, fixture(t, "claude-2.1.281-feedback-survey.txt"))
	if !g.dismiss() {
		t.Fatal("second survey")
	}
	if got := g.herdr.pressed(); len(got) < 2 || !reflect.DeepEqual(got[:2], keys("0", "0")) {
		t.Fatal(got)
	}
}

func TestAnUnreadableFinalSurveyReadReceivesNoZero(t *testing.T) {
	g := newRig(t)
	g.arm("survey_before_first_key", func() { g.herdr.mu.Lock(); g.herdr.failRead = true; g.herdr.mu.Unlock() })
	if g.dismiss() || len(g.herdr.pressed()) != 0 {
		t.Fatal("an unreadable last-moment pane is uncertain")
	}
}

func TestClassifierMatchWithoutAnIdleComposerReceivesNoZero(t *testing.T) {
	g := newRig(t)
	g.herdr.set(g.pane, survey)
	if !tuiprompts.IsFeedbackSurvey(survey) || tuiprompts.SurveyComposerIsIdle(survey) {
		t.Fatal("fixture premise")
	}
	if g.dismiss() || len(g.herdr.pressed()) != 0 {
		t.Fatal("composer uncertainty fails closed")
	}
}

func noKeyAfterRace(t *testing.T, mutate func(g *rig)) {
	t.Helper()
	g := newRig(t)
	g.arm("survey_before_first_key", func() { mutate(g) })
	if g.dismiss() {
		t.Fatal("changed authority must not count as a dismissal")
	}
	if len(g.herdr.pressed()) != 0 {
		t.Fatal("a changed authority receives no key")
	}
}

func TestAnActiveRunReplacementReceivesNoSurveyZero(t *testing.T) {
	noKeyAfterRace(t, func(g *rig) {
		g.exec("UPDATE runs SET state='exited' WHERE id=?", g.run.ID)
		g.fakeRun(g.run.BotID)
	})
}

func TestAPaneReplacementReceivesNoSurveyZero(t *testing.T) {
	noKeyAfterRace(t, func(g *rig) { g.exec("UPDATE runs SET pane_id='pane-replaced' WHERE id=?", g.run.ID) })
}

func TestAHerdrSessionReplacementReceivesNoSurveyZero(t *testing.T) {
	noKeyAfterRace(t, func(g *rig) { g.exec("UPDATE runs SET herdr_session='default' WHERE id=?", g.run.ID) })
}

func TestANativeSessionReplacementReceivesNoSurveyZero(t *testing.T) {
	noKeyAfterRace(t, func(g *rig) { g.exec("UPDATE runs SET native_session_id='native-replaced' WHERE id=?", g.run.ID) })
}

func TestOneStageSurveyDismissalDoesNotPressEnter(t *testing.T) {
	g := newRig(t)
	g.arm("survey_after_zero", func() { g.herdr.set(g.pane, idleClaude) })
	if !g.dismiss() {
		t.Fatal("the authorized 0 key was sent")
	}
	eqKeys(t, g.herdr.pressed(), keys("0"))
}

func TestAZeroTypedIntoTheComposerIsBackspacedAndRetriesAreBounded(t *testing.T) {
	g := newRig(t)
	stray := fixture(t, "claude-2.1.332-survey-stray-zero.txt")
	empty := func(minute string) string {
		return strings.ReplaceAll(strings.ReplaceAll(stray, "❯ 0", "❯ "), "rst 2h 39m", "rst 2h "+minute+"m")
	}
	for round, minute := range []string{"39", "38"} {
		g.herdr.set(g.pane, empty(minute))
		g.arm("survey_after_zero", func() { g.herdr.set(g.pane, stray) })
		if !g.dismiss() {
			t.Fatal(round, "the authorized 0 was sent")
		}
		var want []string
		for range round + 1 {
			want = append(want, "0", "backspace")
		}
		eqKeys(t, g.herdr.pressed(), keys(want...))
	}
	g.herdr.set(g.pane, empty("37"))
	if g.dismiss() || len(g.herdr.pressed()) != 4 {
		t.Fatal("after two cleanups the run gets no more 0")
	}
}

func TestTextTheUserTypedAfterTheZeroIsNotBackspaced(t *testing.T) {
	g := newRig(t)
	stray := fixture(t, "claude-2.1.332-survey-stray-zero.txt")
	g.herdr.set(g.pane, strings.ReplaceAll(stray, "❯ 0", "❯ "))
	g.arm("survey_after_zero", func() { g.herdr.set(g.pane, strings.ReplaceAll(stray, "❯ 0", "❯ 0hello")) })
	if !g.dismiss() {
		t.Fatal("sent")
	}
	eqKeys(t, g.herdr.pressed(), keys("0"))
}

func TestAChangedSecondStageReceivesNoStaleEnter(t *testing.T) {
	g := newRig(t)
	g.arm("survey_before_enter", func() { g.herdr.set(g.pane, permission) })
	if !g.dismiss() {
		t.Fatal("the first 0 was authorized")
	}
	eqKeys(t, g.herdr.pressed(), keys("0"))
}

func TestAnUnreadableFinalSecondStageReadReceivesNoEnter(t *testing.T) {
	g := newRig(t)
	g.arm("survey_before_enter", func() { g.herdr.mu.Lock(); g.herdr.failRead = true; g.herdr.mu.Unlock() })
	if !g.dismiss() {
		t.Fatal("the first 0 was authorized")
	}
	eqKeys(t, g.herdr.pressed(), keys("0"))
}

func TestATruncatedOrForeignReadIsNotASurvey(t *testing.T) {
	g := newRig(t)
	tg, ok := g.s.currentTarget(g.ctx, g.run)
	if !ok {
		t.Fatal("target")
	}
	r, _ := tg.read(g.ctx)
	for _, bad := range []herdr.PaneRead{{PaneID: "other", Source: "visible"}, {PaneID: g.pane, Source: "recent"}, {PaneID: g.pane, Source: "visible", Truncated: true}} {
		if tg.authentic(bad) {
			t.Fatal(bad)
		}
	}
	if !tg.authentic(r) {
		t.Fatal("the fake read is authentic")
	}
}

const agyRule = "────────────────────────────────────────"

const agySurvey = " How's the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n? for shortcuts      Gemini 4 Neon · high\n"

func TestAnAgyFeedbackSurveyIsSkippedWithZeroAndAStrayZeroIsCleared(t *testing.T) {
	for _, c := range []struct {
		name  string
		after string
		want  [][]string
	}{
		{"survey closed", " Gemini 4 Neon\n" + agyRule + "\n>\n" + agyRule + "\n? for shortcuts\n", keys("0")},
		{"zero landed in the composer", " Gemini 4 Neon\n" + agyRule + "\n> 0\n" + agyRule + "\n? for shortcuts\n", keys("0", "backspace")},
	} {
		g := newRig(t)
		g.exec("UPDATE bots SET kind='agy' WHERE id='survey'")
		g.herdr.set(g.pane, agySurvey)
		g.herdr.onKeys = func(k []string) {
			if k[0] == "0" {
				g.herdr.set(g.pane, c.after)
			}
		}
		if !g.dismiss() {
			t.Fatal(c.name)
		}
		eqKeys(t, g.herdr.pressed(), c.want)
	}
}

func TestAnAgyScreenWithoutTheSurveyOrWithChangedAuthorityGetsNoKey(t *testing.T) {
	g := newRig(t)
	g.exec("UPDATE bots SET kind='agy' WHERE id='survey'")
	g.herdr.set(g.pane, "How's the CLI experience so far? Help us improve:\n [1] Good  [2] Fine  [3] Bad  [0] Skip\n我剛剛把問卷原樣貼給你。\n")
	if g.dismiss() || len(g.herdr.pressed()) != 0 {
		t.Fatal("quoted survey")
	}
	g.herdr.set(g.pane, agySurvey)
	g.exec("UPDATE runs SET pane_id='pane-replaced' WHERE id=?", g.run.ID)
	if g.dismiss() || len(g.herdr.pressed()) != 0 {
		t.Fatal("changed pane")
	}
}

func TestALoneZeroInTheComposerIsAStraySurveyAnswer(t *testing.T) {
	r := agyRule
	for _, c := range []struct {
		screen, typed string
		want          bool
	}{
		{" Gemini 4 Neon\n" + r + "\n> 0\n" + r + "\n? for shortcuts\n", "", true},
		{" Gemini 4 Neon\n" + r + "\n>\n" + r + "\n? for shortcuts\n", "", false},
		{" Gemini 4 Neon\n" + r + "\n> 10\n" + r + "\n", "", false},
		{" Gemini 4 Neon\n" + r + "\n> 0 items\n" + r + "\n", "", false},
		{" Gemini 4 Neon\n" + r + "\n> 幫我查0\n" + r + "\n", "幫我查", true},
		{" Gemini 4 Neon\n" + r + "\n> 幫我查\n" + r + "\n", "幫我查", false},
	} {
		if strayZeroAfter(c.screen, c.typed) != c.want {
			t.Errorf("%q %q", c.screen, c.typed)
		}
	}
}

func TestConstantsMatchRust(t *testing.T) {
	src, err := os.ReadFile("../../../../crates/am-lifecycle/src/tui_prompts.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`const SURVEY_SCREEN_CHANGED: &str = "` + ReasonScreenChanged + `";`,
		`const SURVEY_AUTHORITY_CHANGED: &str = "` + ReasonAuthorityChange + `";`,
		`const SURVEY_SEND_FAILED: &str = "` + ReasonSendFailed + `";`,
		`const SURVEY_KEY_NOT_TAKEN: &str = "` + ReasonKeyNotTaken + `";`,
		`const SURVEY_ZERO_TYPED: &str = "` + ReasonZeroTyped + `";`,
		"const SETTLE: Duration = Duration::from_millis(700);",
		"const SURVEY_MOUNT_GRACE: Duration = Duration::from_millis(900);",
		"const MAX_STRAY_CLEANUPS: u8 = 2;",
		`am_base::agy_screen::stray_zero_after(&after.text, "")`,
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("drifted from Rust: %s", want)
		}
	}
	if Settle != 700*time.Millisecond || MountGrace != 900*time.Millisecond || MaxStrayCleanups != 2 {
		t.Fatal("constants")
	}
}

func (g *rig) afterReads(hooks map[int]func()) {
	g.herdr.mu.Lock()
	g.herdr.onRead = func(n int) {
		if fn := hooks[n]; fn != nil {
			fn()
		}
	}
	g.herdr.mu.Unlock()
}

func (g *rig) movePane(pane string) func() {
	return func() { g.exec("UPDATE runs SET pane_id=? WHERE id=?", pane, g.run.ID) }
}

func (g *rig) agy(screen string) {
	g.exec("UPDATE bots SET kind='agy' WHERE id='survey'")
	g.herdr.set(g.pane, screen)
}

const agyStray = " Gemini 4 Neon\n" + agyRule + "\n> 0\n" + agyRule + "\n? for shortcuts\n"

func TestAnAuthorityChangeAfterTheFinalSurveyReadSendsNoZero(t *testing.T) {
	g := newRig(t)
	g.afterReads(map[int]func(){2: g.movePane("pane-replaced")})
	if g.dismiss() || len(g.herdr.pressed()) != 0 {
		t.Fatal("the check after the final read refuses the 0")
	}
}

func TestAnAuthorityThatChangedAndCameBackBeforeTheFinalReadSendsNoZero(t *testing.T) {
	g := newRig(t)
	g.arm("survey_before_first_key", g.movePane("pane-replaced"))
	g.afterReads(map[int]func(){2: g.movePane(g.pane)})
	if g.dismiss() || len(g.herdr.pressed()) != 0 {
		t.Fatal("the check before the final read refuses the 0")
	}
}

func TestAnAuthorityChangeBeforeTheStrayZeroBackspaceSendsNoBackspace(t *testing.T) {
	g := newRig(t)
	stray := fixture(t, "claude-2.1.332-survey-stray-zero.txt")
	g.herdr.set(g.pane, strings.ReplaceAll(stray, "❯\u00a00", "❯\u00a0"))
	g.arm("survey_after_zero", func() { g.herdr.set(g.pane, stray) })
	g.arm("survey_before_backspace", g.movePane("pane-replaced"))
	g.dismiss()
	eqKeys(t, g.herdr.pressed(), keys("0"))
}

func TestAnAuthorityChangeAfterTheZeroSkipsTheSecondStage(t *testing.T) {
	g := newRig(t)
	g.arm("survey_after_zero", g.movePane("pane-replaced"))
	g.afterReads(map[int]func(){4: g.movePane(g.pane)})
	if !g.dismiss() {
		t.Fatal("the first 0 was authorized")
	}
	eqKeys(t, g.herdr.pressed(), keys("0"))
}

func TestAnAuthorityChangeAroundTheFinalSecondStageReadSendsNoEnter(t *testing.T) {
	for name, set := range map[string]func(g *rig){
		"after the final read": func(g *rig) { g.afterReads(map[int]func(){5: g.movePane("pane-replaced")}) },
		"changed and came back": func(g *rig) {
			g.arm("survey_before_enter", g.movePane("pane-replaced"))
			g.afterReads(map[int]func(){5: g.movePane(g.pane)})
		},
	} {
		g := newRig(t)
		set(g)
		if !g.dismiss() {
			t.Fatal(name, "the first 0 was authorized")
		}
		eqKeys(t, g.herdr.pressed(), keys("0"))
	}
}

func TestAnAgySurveyThatClosedOrMovedBetweenReadsGetsNoZero(t *testing.T) {
	for name, hook := range map[string]func(g *rig) func(){
		"closed":    func(g *rig) func() { return func() { g.herdr.set(g.pane, agyStray) } },
		"truncated": func(g *rig) func() { return func() { g.herdr.mu.Lock(); g.herdr.truncate = true; g.herdr.mu.Unlock() } },
		"moved":     func(g *rig) func() { return g.movePane("pane-replaced") },
	} {
		g := newRig(t)
		g.agy(agySurvey)
		g.afterReads(map[int]func(){map[string]int{"closed": 1, "truncated": 1, "moved": 2}[name]: hook(g)})
		if g.dismiss() || len(g.herdr.pressed()) != 0 {
			t.Fatal(name, g.herdr.pressed())
		}
	}
}

func TestAnAgyStrayZeroOnAReplacedOrForeignPaneGetsNoBackspace(t *testing.T) {
	for name, after := range map[string]func(g *rig){
		"pane replaced": func(g *rig) { g.movePane("pane-replaced")() },
		"truncated read": func(g *rig) {
			g.herdr.mu.Lock()
			g.herdr.truncate = true
			g.herdr.mu.Unlock()
		},
	} {
		g := newRig(t)
		g.agy(agySurvey)
		g.herdr.onKeys = func(k []string) {
			if k[0] == "0" {
				g.herdr.set(g.pane, agyStray)
				after(g)
			}
		}
		if !g.dismiss() {
			t.Fatal(name, "the 0 was authorized")
		}
		eqKeys(t, g.herdr.pressed(), keys("0"))
	}
}

func TestAnAgySurveySeenOnlyInATruncatedFirstReadGetsNoZero(t *testing.T) {
	g := newRig(t)
	g.agy(agySurvey)
	g.herdr.truncate = true
	g.afterReads(map[int]func(){1: func() { g.herdr.mu.Lock(); g.herdr.truncate = false; g.herdr.mu.Unlock() }})
	if g.dismiss() || len(g.herdr.pressed()) != 0 {
		t.Fatal(g.herdr.pressed())
	}
}
