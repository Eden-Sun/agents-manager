package claudesessionwatch

import (
	"context"
	"errors"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	withHook = `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"bash '/Users/me/.claude/hooks/herdr-agent-state.sh' session"}]}],"PreToolUse":[]}}`
	rtkOnly  = `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"rtk hook claude"}]}]}}`
)

func str(s string) *string { return &s }

func TestOnlyASessionStartHookNamingTheHerdrScriptCounts(t *testing.T) {
	t.Parallel()
	if SettingsHookState(str(withHook)) != HookPresent {
		t.Fatal("a SessionStart hook naming the herdr script is present")
	}
	if SettingsHookState(str(rtkOnly)) != HookMissing {
		t.Fatal("mac_builder 的 .claude-cc1 就是這個形狀")
	}
	if SettingsHookState(nil) != HookMissing || SettingsHookState(str("not json")) != HookMissing {
		t.Fatal("a missing or unreadable settings.json has no hook")
	}
	if SettingsHookState(str(strings.ReplaceAll(withHook, "SessionStart", "Stop"))) != HookMissing {
		t.Fatal("掛在別的事件不算")
	}
	if SettingsHookState(str(strings.ReplaceAll(rtkOnly, "PreToolUse", "SessionStart"))) != HookMissing {
		t.Fatal("SessionStart 上別的 hook 不算 herdr 的")
	}
}

type fileEntry struct {
	text *string
	err  error
}

type fake struct {
	mu        sync.Mutex
	dirs      []ConfigDir
	files     map[string]fileEntry
	installOK bool
	lies      bool
	installed []string
}

func (f *fake) ConfigDirs(context.Context, string) []ConfigDir { return f.dirs }

func (f *fake) ReadSettings(_ context.Context, _, dir string) (*string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e := f.files[dir]
	return e.text, e.err
}

func (f *fake) Install(_ context.Context, _, dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installed = append(f.installed, dir)
	if !f.installOK {
		return errors.New("herdr 回非 0")
	}
	if !f.lies {
		f.files[dir] = fileEntry{text: str(withHook)}
	}
	return nil
}

func macBuilderLike(installOK, lies bool) *fake {
	return &fake{
		dirs: []ConfigDir{
			{Identities: []string{"", "cc0"}, Dir: "/Users/me/.claude"},
			{Identities: []string{"cc1"}, Dir: "/Users/me/.claude-cc1"},
			{Identities: []string{"cc3"}, Dir: "/Users/me/.claude-cc3"},
		},
		files: map[string]fileEntry{
			"/Users/me/.claude":     {text: str(withHook)},
			"/Users/me/.claude-cc1": {text: str(rtkOnly)},
			"/Users/me/.claude-cc3": {err: errors.New("目錄不存在")},
		},
		installOK: installOK,
		lies:      lies,
	}
}

func TestAMissingHookIsInstalledAndVerifiedWhilePresentAndUnreadableDirsAreLeftAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := macBuilderLike(true, false)
	handled := EnsureHost(ctx, f, &Attempts{}, "mac_builder")
	if len(handled) != 1 {
		t.Fatalf("%+v", handled)
	}
	if handled[0].Dir.Dir != "/Users/me/.claude-cc1" || handled[0].Outcome != (Outcome{Kind: Installed}) {
		t.Fatalf("%+v", handled[0])
	}
	if !reflect.DeepEqual(f.installed, []string{"/Users/me/.claude-cc1"}) {
		t.Fatalf("只動缺的那個，不碰已有 hook 的與不存在的目錄: %v", f.installed)
	}
	if again := EnsureHost(ctx, f, &Attempts{}, "mac_builder"); len(again) != 0 {
		t.Fatalf("冪等：裝好後第二輪什麼都不做: %+v", again)
	}
	if len(f.installed) != 1 {
		t.Fatalf("installed %v", f.installed)
	}
}

func TestAnInstallThatClaimsSuccessButLeavesNoHookIsAFailureAndIsNotRetriedWithinTheBackoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := macBuilderLike(true, true)
	now := time.Unix(1000, 0)
	attempts := &Attempts{Now: func() time.Time { return now }}
	handled := EnsureHost(ctx, f, attempts, "mac_builder")
	if len(handled) == 0 || handled[0].Outcome.Kind != Failed || !strings.Contains(handled[0].Outcome.Why, "仍沒有") {
		t.Fatalf("%+v", handled)
	}
	now = now.Add(RetryAfter - time.Second)
	again := EnsureHost(ctx, f, attempts, "mac_builder")
	if len(again) == 0 || again[0].Outcome.Kind != Failed {
		t.Fatalf("仍回報失敗: %+v", again)
	}
	if len(f.installed) != 1 {
		t.Fatalf("退避期內不重跑安裝: %v", f.installed)
	}
	now = now.Add(time.Second)
	EnsureHost(ctx, f, attempts, "mac_builder")
	if len(f.installed) != 1 {
		t.Fatalf("a round inside the backoff restamps the failure, as in Rust: %v", f.installed)
	}
	now = now.Add(RetryAfter)
	EnsureHost(ctx, f, attempts, "mac_builder")
	if len(f.installed) != 2 {
		t.Fatalf("the install must be retried once a full backoff passes without a round: %v", f.installed)
	}
}

const runsSeed = `
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/x','x','mac_builder','t');
INSERT INTO bots(id,project_id,name,kind,identity,inject_hooks,effort,fast,hook_token,created_at) VALUES('b-cc1','p1','b-cc1','claude','cc1',0,'high',0,'t1','t');
INSERT INTO bots(id,project_id,name,kind,identity,inject_hooks,effort,fast,hook_token,created_at) VALUES('b-cc0','p1','b-cc0','claude','cc0',0,'high',0,'t2','t');
INSERT INTO bots(id,project_id,name,kind,identity,inject_hooks,effort,fast,hook_token,created_at) VALUES('b-hooked','p1','b-hooked','claude','cc1',1,'high',0,'t3','t');
INSERT INTO bots(id,project_id,name,kind,identity,inject_hooks,effort,fast,hook_token,created_at) VALUES('b-manual','p1','b-manual','claude','cc1',0,'high',0,'t4','t');
INSERT INTO runs(id,bot_id,state,adopted,native_session_id,started_at) VALUES('r-b-cc1','b-cc1','running',1,'','2026-10-30T06:00:00.000Z');
INSERT INTO runs(id,bot_id,state,adopted,native_session_id,started_at) VALUES('r-b-cc0','b-cc0','running',1,'sess-1','2026-10-30T06:00:00.000Z');
INSERT INTO runs(id,bot_id,state,adopted,native_session_id,started_at) VALUES('r-b-hooked','b-hooked','running',1,'','2026-10-30T06:00:00.000Z');
INSERT INTO runs(id,bot_id,state,adopted,native_session_id,started_at) VALUES('r-b-manual','b-manual','running',0,'','2026-10-30T06:00:00.000Z');
`

func alerts(t *testing.T, s *db.CoreStore) []string {
	t.Helper()
	var out []string
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT payload_json FROM supervisor_inbox WHERE kind = 'ops_alert' ORDER BY event_key")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func find(list []string, needle string) (string, bool) {
	for _, p := range list {
		if strings.Contains(p, needle) {
			return p, true
		}
	}
	return "", false
}

var macBuilderUp = []Host{{Name: "mac_builder", Connected: true}}

func TestAFailedInstallAndTheStuckChildBehindItEachRaiseOneOpsAlertNamingTheDir(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := testdb.ShadowStore(t, runsSeed)
	f, attempts := macBuilderLike(false, false), &Attempts{}
	SweepOnce(ctx, store, f, attempts, macBuilderUp, "2026-10-30T06:05:00.000Z")
	SweepOnce(ctx, store, f, attempts, macBuilderUp, "2026-10-30T06:05:00.000Z")
	a := alerts(t, store)
	if len(a) != 2 {
		t.Fatalf("目錄一則、run 一則；第二輪不重推：%v", a)
	}
	dirAlert, ok := find(a, "claude_identity_hook_install_failed")
	if !ok || !strings.Contains(dirAlert, "/Users/me/.claude-cc1") || !strings.Contains(dirAlert, "herdr 回非 0") {
		t.Fatalf("install alert: %s", dirAlert)
	}
	runAlert, ok := find(a, "claude_child_no_session")
	if !ok || !strings.Contains(runAlert, "b-cc1") || !strings.Contains(runAlert, "自動補裝失敗") {
		t.Fatalf("run alert: %s", runAlert)
	}
	for _, other := range []string{"b-cc0", "b-hooked", "b-manual"} {
		if _, hit := find(a, other); hit {
			t.Fatalf("有 session／有 hook／不是領養的都不報：%v", a)
		}
	}
}

func TestASuccessfulInstallRaisesNoInstallAlertButStillTellsTheStuckChildToRestart(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, runsSeed)
	SweepOnce(context.Background(), store, macBuilderLike(true, false), &Attempts{}, macBuilderUp, "2026-10-30T06:05:00.000Z")
	a := alerts(t, store)
	if _, hit := find(a, "hook_install_failed"); hit {
		t.Fatalf("%v", a)
	}
	runAlert, ok := find(a, "claude_child_no_session")
	if !ok || !strings.Contains(runAlert, "剛補裝好") || !strings.Contains(runAlert, "重開") {
		t.Fatalf("run alert: %s", runAlert)
	}
}

func TestARunYoungerThanTheThresholdIsNotFlagged(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, runsSeed)
	SweepOnce(context.Background(), store, macBuilderLike(true, false), &Attempts{}, macBuilderUp, "2026-10-30T05:59:00.000Z")
	if _, hit := find(alerts(t, store), "claude_child_no_session"); hit {
		t.Fatal("a run younger than the threshold must not be flagged")
	}
}

func TestADisconnectedHostIsNotProbed(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, runsSeed)
	f := macBuilderLike(true, false)
	SweepOnce(context.Background(), store, f, &Attempts{}, []Host{{Name: "mac_builder"}}, "2026-10-30T05:59:00.000Z")
	if len(f.installed) != 0 {
		t.Fatalf("a host that is not connected must be left alone: %v", f.installed)
	}
}

func TestPreflightIsSilentWhenTheIdentityIsFineOrGetsFixedAndWarnsWhenItCannot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if w, ok := Preflight(ctx, macBuilderLike(true, false), "mac_builder", str("cc0")); ok {
		t.Fatalf("cc0 與預設是同一個目錄，本來就有: %s", w)
	}
	if w, ok := Preflight(ctx, macBuilderLike(true, false), "mac_builder", str("cc1")); ok {
		t.Fatalf("缺但補上了: %s", w)
	}
	warn, ok := Preflight(ctx, macBuilderLike(false, false), "mac_builder", str("cc1"))
	if !ok || !strings.Contains(warn, "/Users/me/.claude-cc1") || !strings.Contains(warn, "不會有 session") {
		t.Fatalf("補不上要警告: %q", warn)
	}
	if w, ok := Preflight(ctx, macBuilderLike(false, false), "mac_builder", str("nope")); ok {
		t.Fatalf("不認得的身分不在這裡報: %s", w)
	}
	if _, ok := Preflight(ctx, macBuilderLike(true, false), "mac_builder", nil); ok {
		t.Fatal("no identity means the default directory, which already has the hook")
	}
}

func rustSource(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../../daemon/src/claude_session_watch.rs")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSQLTextsAndConstantsMatchTheRustSourceVerbatim(t *testing.T) {
	t.Parallel()
	src := rustSource(t)
	joined := regexp.MustCompile(`\\\n\s*`).ReplaceAllString(src, "")
	if !strings.Contains(joined, `"`+sqlStuckRuns+`"`) {
		t.Fatalf("stuck_runs SQL drifted from Rust:\n%s", sqlStuckRuns)
	}
	for _, want := range []string{
		"pub const SWEEP: Duration = Duration::from_secs(300);",
		"pub const NO_SESSION_AFTER: Duration = Duration::from_secs(180);",
		"pub const RETRY_AFTER: Duration = Duration::from_secs(3600);",
		"const EXEC_TIMEOUT: Duration = Duration::from_secs(40);",
		`pub const HOOK_MARK: &str = "herdr-agent-state";`,
		`"claude session watcher", SWEEP, Duration::from_secs(90),`,
		`"ops_alert:daemon:claude_child_no_session:{}"`,
		`"ops_alert:daemon:claude_identity_hook_install_failed:{}:{}"`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Rust no longer contains %s", want)
		}
	}
	if Sweep != 300*time.Second || FirstSweep != 90*time.Second || NoSessionAfter != 180*time.Second || RetryAfter != time.Hour || ExecTimeout != 40*time.Second || HookMark != "herdr-agent-state" {
		t.Fatal("a constant drifted from the Rust value")
	}
	texts := map[string]string{
		"{} 的 claude config 目錄 {} 缺 herdr 的 SessionStart hook（{HOOK_MARK}），daemon 自動補裝失敗：{why}。用這個身分開的 claude 子 agent 綁不到 session、回合只能靠畫面快照（completed_fallback）。": "",
		"在 {} 上手動跑 `{}`，確認 settings.json 的 hooks.SessionStart 有 {HOOK_MARK}。daemon 約 1 小時後會再試一次。":                                                                 "",
		"原因：身分目錄 {} 缺 herdr 的 SessionStart hook（{HOOK_MARK}），自動補裝失敗：{why}。手動補裝：`{}`":                                                                              "",
		"身分目錄 {} 缺 hook，daemon 剛補裝好；這顆要重開才會綁上 session":                                                                                                            "",
		"身分目錄的 herdr hook 在；查 `herdr agent get` 的 agent_session、`herdr integration status` 是不是過期":                                                                 "",
		"claude 子 agent `{}`（{}，身分 {}）已經在跑超過 {} 秒，還是沒有 session 登記：讀不到對話檔，每個回合都只能靠畫面快照。{cause}":                                                                    "",
		"hook 到位後這顆 agent 要重開（/exit 後 `herdr agent start … -- --resume <session>`）才會綁上 session。":                                                                  "",
		"身分目錄 {} 缺 herdr 的 SessionStart hook（{HOOK_MARK}），啟動前自動補裝失敗：{why}。這顆 claude 不會有 session（讀不到對話檔、回合只能靠畫面快照）。手動補裝：`{}`":                                      "",
		"herdr integration install 回報成功，但 settings.json 仍沒有 SessionStart hook":                                                                                    "",
		"裝完重讀 settings.json 失敗：{e}": "",
	}
	for want := range texts {
		if !strings.Contains(src, want) {
			t.Errorf("Rust wording changed, update the Go text: %s", want)
		}
	}
}

func TestAlertPayloadsCarryTheRustWording(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := testdb.ShadowStore(t, runsSeed)
	SweepOnce(ctx, store, macBuilderLike(false, false), &Attempts{}, macBuilderUp, "2026-10-30T06:05:00.000Z")
	a := alerts(t, store)
	dirAlert, _ := find(a, "claude_identity_hook_install_failed")
	for _, want := range []string{
		`"subject":"mac_builder:/Users/me/.claude-cc1"`,
		"mac_builder 的 claude config 目錄 cc1（/Users/me/.claude-cc1） 缺 herdr 的 SessionStart hook（herdr-agent-state），daemon 自動補裝失敗：herdr 回非 0。用這個身分開的 claude 子 agent 綁不到 session、回合只能靠畫面快照（completed_fallback）。",
		"在 mac_builder 上手動跑 `CLAUDE_CONFIG_DIR='/Users/me/.claude-cc1' herdr integration install claude`，確認 settings.json 的 hooks.SessionStart 有 herdr-agent-state。daemon 約 1 小時後會再試一次。",
	} {
		if !strings.Contains(dirAlert, want) {
			t.Errorf("install alert lacks %s\n%s", want, dirAlert)
		}
	}
	runAlert, _ := find(a, "claude_child_no_session")
	for _, want := range []string{
		`"bot_id":"b-cc1"`, `"bot_name":"b-cc1"`, `"run_id":"r-b-cc1"`, `"subject":"b-cc1"`, `"source":"daemon"`,
		"claude 子 agent `b-cc1`（mac_builder，身分 cc1）已經在跑超過 180 秒，還是沒有 session 登記：讀不到對話檔，每個回合都只能靠畫面快照。原因：身分目錄 cc1（/Users/me/.claude-cc1） 缺 herdr 的 SessionStart hook（herdr-agent-state），自動補裝失敗：herdr 回非 0。手動補裝：`CLAUDE_CONFIG_DIR='/Users/me/.claude-cc1' herdr integration install claude`",
	} {
		if !strings.Contains(runAlert, want) {
			t.Errorf("run alert lacks %s\n%s", want, runAlert)
		}
	}
	if got := (ConfigDir{Identities: []string{"", "cc0"}, Dir: "/d"}).Label(); got != "預設／cc0（/d）" {
		t.Fatalf("label = %s", got)
	}
}
