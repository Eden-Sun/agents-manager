package upstreamupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

type fakeSources struct {
	mu       sync.Mutex
	upstream map[string]Result
	disk     map[string]string
	calls    int
	idle     map[string]bool
}

func newFake(claude, codex Result, claudeDisk, codexDisk string) *fakeSources {
	return &fakeSources{
		upstream: map[string]Result{"claude": claude, "codex": codex, "herdr": Ok("0.9.3"), "grok": Ok("1.0.46"), "agy": Ok("1.4.5"), "muse": Ok("1.4.28")},
		disk:     map[string]string{"claude": claudeDisk, "codex": codexDisk, "herdr": "herdr 0.9.3", "grok": "grok 1.0.46 (2765805b9442)", "agy": "1.4.5", "muse": "1.4.28"},
		idle:     map[string]bool{},
	}
}

func (f *fakeSources) setDisk(kind, v string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.disk[kind] = v
}

func (f *fakeSources) setUpstream(kind string, r Result) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upstream[kind] = r
}

func (f *fakeSources) Upstream(_ context.Context, kind string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	r := f.upstream[kind]
	if r.Bad {
		return "", errors.New(r.Err)
	}
	return r.Value, nil
}

func (*fakeSources) Hosts(context.Context, string) []string { return []string{"local"} }

func (f *fakeSources) Installed(_ context.Context, _, kind string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.disk[kind], nil
}

func (f *fakeSources) InUse(_ context.Context, _, kind string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.idle[kind]
}

type tickEnv struct {
	t      *testing.T
	last   FileLast
	events []map[string]any
}

func newTickEnv(t *testing.T) *tickEnv {
	return &tickEnv{t: t, last: FileLast{FS: localfs.New(), Path: filepath.Join(t.TempDir(), LastFile)}}
}

func (e *tickEnv) emit(_ context.Context, kind string, payload map[string]any) {
	if kind != "upstream_update" {
		e.t.Fatalf("event kind = %s", kind)
	}
	e.events = append(e.events, payload)
}

func (e *tickEnv) tick(w *Watch, src Sources, auto ...string) []map[string]any {
	before := len(e.events)
	out := w.Tick(context.Background(), e.emit, src, e.last, auto)
	if len(e.events)-before != len(out) {
		e.t.Fatalf("every returned event must have been emitted: %d emitted, %d returned", len(e.events)-before, len(out))
	}
	return out
}

func of(evs []map[string]any, kind string) map[string]any {
	for _, e := range evs {
		if e["kind"] == kind {
			return e
		}
	}
	return nil
}

func host0(ev map[string]any) map[string]any {
	hosts, _ := ev["hosts"].([]any)
	if len(hosts) == 0 {
		return nil
	}
	h, _ := hosts[0].(map[string]any)
	return h
}

func text(ev map[string]any) string {
	s, _ := ev["text"].(string)
	return s
}

func TestClaudeViaNpmNotifiesOnceThenClearsWhenTheDiskCatchesUp(t *testing.T) {
	t.Parallel()
	e, w := newTickEnv(t), &Watch{}
	src := newFake(Ok("2.1.283"), Ok("0.157.0"), "2.1.281 (Claude Code)", "codex-cli 0.157.0")
	evs := e.tick(w, src)
	c := of(evs, "claude")
	if c == nil || c["notify"] != "update" || !strings.Contains(text(c), "2.1.283") || c["notified_version"] != "2.1.283" {
		t.Fatalf("第一輪要推: %v", c)
	}
	if codex := of(evs, "codex"); codex == nil || codex["notify"] != nil || codex["text"] != nil {
		t.Fatalf("%v", codex)
	}
	if again := e.tick(w, src); len(again) != 0 {
		t.Fatalf("同一版不重複通知: %v", again)
	}
	w2 := &Watch{}
	for _, ev := range e.tick(w2, src) {
		if ev["notify"] != nil {
			t.Fatalf("重啟後同一版不重報：%v", ev)
		}
	}
	src.setDisk("claude", "2.1.283 (Claude Code)")
	c = of(e.tick(w2, src), "claude")
	if c == nil || c["has_update"] != false || c["notify"] != nil {
		t.Fatalf("%v", c)
	}
	if len(w2.Snapshot()) != len(Kinds) {
		t.Fatalf("snapshot has %d kinds", len(w2.Snapshot()))
	}
}

func TestGrokNotifiesEachNewStableOnceAndClearsWhenTheHostCatchesUp(t *testing.T) {
	t.Parallel()
	e, w := newTickEnv(t), &Watch{}
	src := newFake(Ok("2.1.283"), Ok("0.157.0"), "2.1.283 (Claude Code)", "codex-cli 0.157.0")
	src.setUpstream("grok", Ok("1.0.47"))
	g := of(e.tick(w, src), "grok")
	if g == nil || g["notify"] != "update" || g["has_update"] != true || !strings.Contains(text(g), "grok update") {
		t.Fatalf("grok 落後要推: %v", g)
	}
	if again := e.tick(w, src); len(again) != 0 {
		t.Fatalf("同一版不重複通知: %v", again)
	}
	src.setDisk("grok", "grok 1.0.47 (abcdef012345)")
	g = of(e.tick(w, src), "grok")
	if g == nil || g["has_update"] != false || g["notify"] != nil {
		t.Fatalf("裝好了只收掉提示，不再通知: %v", g)
	}
}

func TestAgyNotifiesEachNewManifestVersionOnceAndClearsWhenTheHostCatchesUp(t *testing.T) {
	t.Parallel()
	e, w := newTickEnv(t), &Watch{}
	src := newFake(Ok("2.1.283"), Ok("0.157.0"), "2.1.283 (Claude Code)", "codex-cli 0.157.0")
	src.setDisk("agy", "1.4.2")
	a := of(e.tick(w, src), "agy")
	if a == nil || a["notify"] != "update" || a["has_update"] != true || host0(a)["installed_version"] != "1.4.2" {
		t.Fatalf("agy 落後要推: %v", a)
	}
	if again := e.tick(w, src); len(again) != 0 {
		t.Fatalf("同一版不重複通知: %v", again)
	}
	src.setDisk("agy", "1.4.5")
	a = of(e.tick(w, src), "agy")
	if a == nil || a["has_update"] != false || a["notify"] != nil {
		t.Fatalf("升好了只收掉提示，不再通知: %v", a)
	}
}

func TestNoteInstalledClearsAnAgyHostThatJustCaughtUp(t *testing.T) {
	t.Parallel()
	e, w := newTickEnv(t), &Watch{}
	src := newFake(Ok("2.1.283"), Ok("0.157.0"), "2.1.283 (Claude Code)", "codex-cli 0.157.0")
	src.setDisk("agy", "1.4.2")
	e.tick(w, src)
	if s, _ := w.status("agy"); !s.HasUpdate {
		t.Fatalf("%+v", s)
	}
	before := len(e.events)
	w.NoteInstalled(context.Background(), e.emit, "agy", "local", "1.4.5")
	agy, _ := w.status("agy")
	if agy.HasUpdate || val(agy.Hosts[0].InstalledVersion) != "1.4.5" || agy.Hosts[0].Behind {
		t.Fatalf("%+v", agy)
	}
	if len(e.events) != before+1 {
		t.Fatal("a corrected snapshot must be announced")
	}
	ev := e.events[before]
	if ev["kind"] != "agy" || ev["has_update"] != false || ev["text"] != nil {
		t.Fatalf("%v", ev)
	}
	if notify, present := ev["notify"]; !present || notify != nil {
		t.Fatalf("the correction carries an explicit null notify: %v", ev)
	}
	w.NoteInstalled(context.Background(), e.emit, "agy", "elsewhere", "1.4.5")
	w.NoteInstalled(context.Background(), e.emit, "no-such-kind", "local", "1.4.5")
	if len(e.events) != before+1 {
		t.Fatal("an unknown host or kind changes nothing")
	}
}

func TestNoteInstalledOnClaudeRecomputesTheFleetTarget(t *testing.T) {
	t.Parallel()
	e, w := newTickEnv(t), &Watch{}
	w.SetSnapshot(BuildStatus("claude", Ok("2.1.283"), []Disk{disk("local", "2.1.281"), disk("m2", "2.1.283")}, nil))
	w.NoteInstalled(context.Background(), e.emit, "claude", "local", "2.1.284")
	s, _ := w.status("claude")
	if val(s.TargetVersion) != "2.1.284" || !s.HasUpdate || s.Hosts[0].Behind || !s.Hosts[1].Behind {
		t.Fatalf("the newest installed version becomes the fleet target: %+v", s)
	}
	w.NoteInstalled(context.Background(), e.emit, "claude", "m2", "2.1.284")
	s, _ = w.status("claude")
	if s.HasUpdate || s.CheckedAt == nil {
		t.Fatalf("%+v", s)
	}
}

func TestCodexViaReleasesNotifiesANewerReleaseAndEachLaterOne(t *testing.T) {
	t.Parallel()
	e, w := newTickEnv(t), &Watch{}
	src := newFake(Ok("2.1.281"), Ok("0.157.0"), "2.1.281", "codex-cli 0.156.1")
	c := of(e.tick(w, src), "codex")
	if c == nil || c["notify"] != "update" || !strings.Contains(text(c), "需先安裝") {
		t.Fatalf("%v", c)
	}
	src.setUpstream("codex", Ok("0.158.0"))
	w.ForgetUpstream()
	c = of(e.tick(w, src), "codex")
	if c == nil || c["notify"] != "update" || c["latest_version"] != "0.158.0" {
		t.Fatalf("新的一版要再通知: %v", c)
	}
}

func TestHerdrNotifiesEachUpstreamVersionOnce(t *testing.T) {
	t.Parallel()
	e, w := newTickEnv(t), &Watch{}
	src := newFake(Ok("2.1.281"), Ok("0.157.0"), "2.1.281", "codex-cli 0.157.0")
	src.setDisk("herdr", "herdr 0.9.1")
	h := of(e.tick(w, src), "herdr")
	if h == nil || h["notify"] != "update" || h["target_version"] != "0.9.3" || host0(h)["behind"] != true || !strings.Contains(text(h), "herdr 上游有新版 0.9.3") {
		t.Fatalf("herdr 要推: %v", h)
	}
	if of(e.tick(w, src), "herdr") != nil {
		t.Fatal("同一版不重複通知")
	}
	if got := e.last.Load(context.Background())["herdr"]; got != "0.9.3" {
		t.Fatalf("last notified herdr = %q", got)
	}
}

func TestUpstreamResultsAreCachedButFailuresAreRetried(t *testing.T) {
	t.Parallel()
	e, w := newTickEnv(t), &Watch{}
	now := time.Unix(1000, 0)
	w.Mono = func() time.Time { return now }
	src := newFake(Ok("2.1.283"), Failed("GitHub HTTP 403 rate limit"), "2.1.283", "codex-cli 0.157.0")
	e.tick(w, src)
	if src.calls != 6 {
		t.Fatalf("claude、codex、herdr、grok、agy、muse 各問一次: %d", src.calls)
	}
	e.tick(w, src)
	if src.calls != 7 {
		t.Fatalf("claude、herdr、grok、agy、muse 用快取，只有失敗的 codex 重問: %d", src.calls)
	}
	now = now.Add(upstreamTTL - time.Second)
	e.tick(w, src)
	if src.calls != 8 {
		t.Fatalf("a result inside the TTL is reused: %d", src.calls)
	}
	now = now.Add(time.Second)
	e.tick(w, src)
	if src.calls != 14 {
		t.Fatalf("every upstream is asked again once the TTL has passed: %d", src.calls)
	}
}

func TestAnUnreachableUpstreamIsAnnouncedOnceNotSilentlySkipped(t *testing.T) {
	t.Parallel()
	e, w := newTickEnv(t), &Watch{}
	src := newFake(Failed("連不上 npm registry：dns error"), Ok("0.157.0"), "2.1.281", "codex-cli 0.157.0")
	c := of(e.tick(w, src), "claude")
	if c == nil || c["notify"] != "error" || !strings.Contains(text(c), "dns error") || c["latest_version"] != nil || c["has_update"] != false {
		t.Fatalf("%v", c)
	}
	if of(e.tick(w, src), "claude") != nil {
		t.Fatal("持續抓不到不重複推")
	}
	src.setUpstream("claude", Ok("2.1.283"))
	c = of(e.tick(w, src), "claude")
	if c == nil || c["notify"] != "update" || c["error"] != nil {
		t.Fatalf("恢復之後照常通知新版: %v", c)
	}
}

func TestBehindTargetIsOnlyGivenForAHostThatIsBehind(t *testing.T) {
	t.Parallel()
	w := &Watch{}
	w.SetSnapshot(BuildStatus("codex-behind-test", Ok("0.159.0"), []Disk{disk("bt-old", "codex-cli 0.157.1"), disk("bt-new", "codex-cli 0.159.0")}, nil))
	if v, ok := w.BehindTargetForHost("codex-behind-test", "bt-old"); !ok || v != "0.159.0" {
		t.Fatalf("%q, %v", v, ok)
	}
	for _, c := range [][2]string{{"codex-behind-test", "bt-new"}, {"codex-behind-test", "bt-missing"}, {"no-such-kind", "bt-old"}} {
		if v, ok := w.BehindTargetForHost(c[0], c[1]); ok {
			t.Errorf("%v must have no behind target, got %q", c, v)
		}
	}
	if v, ok := w.LatestTargetForHost("codex-behind-test", "bt-new"); !ok || v != "0.159.0" {
		t.Fatalf("the latest target is given to every host of a kind with an update: %q, %v", v, ok)
	}
	if _, ok := w.LatestTargetForHost("codex-behind-test", "bt-missing"); ok {
		t.Fatal("an unknown host has no target")
	}
	w.SetSnapshot(BuildStatus("claude", Ok("2.1.283"), []Disk{disk("local", "2.1.283 (Claude Code)"), {Host: "down", Line: Failed("timeout")}}, nil))
	if v, ok := w.InstalledClaudeVersion("local"); !ok || v != "2.1.283" {
		t.Fatalf("%q, %v", v, ok)
	}
	for _, host := range []string{"down", "nowhere"} {
		if _, ok := w.InstalledClaudeVersion(host); ok {
			t.Errorf("%s has no known claude version", host)
		}
	}
}

func TestTickWithAutoUpdateSuppressesNotificationAndMarksAutoUpdate(t *testing.T) {
	t.Parallel()
	e, w := newTickEnv(t), &Watch{}
	src := newFake(Ok("2.1.283"), Ok("0.158.0"), "2.1.281", "codex-cli 0.157.0")
	evs := e.tick(w, src, "claude")
	claude := of(evs, "claude")
	if claude == nil || claude["notify"] != nil || claude["auto_update"] != true || claude["has_update"] != true {
		t.Fatalf("開了自動更新不跳通知: %v", claude)
	}
	codex := of(evs, "codex")
	if codex == nil || codex["notify"] != "update" || codex["auto_update"] != false {
		t.Fatalf("沒開自動更新照舊通知: %v", codex)
	}
	if got := e.last.Load(context.Background())["claude"]; got != "2.1.283" {
		t.Fatalf("an auto-updated version is still recorded as notified, got %q", got)
	}
}

func TestAnIdleKindPushesNothingAndDoesNotRecordTheVersionAsNotified(t *testing.T) {
	t.Parallel()
	e, w := newTickEnv(t), &Watch{}
	src := newFake(Ok("0.157.0"), Ok("0.160.0"), "2.1.281 (Claude Code)", "codex-cli 0.157.0")
	src.idle["codex"] = true
	c := of(e.tick(w, src), "codex")
	if c == nil || c["notify"] != nil || c["has_update"] != false || host0(c)["behind"] != true {
		t.Fatalf("沒在用不推、behind 照舊是真實值: %v", c)
	}
	if _, recorded := e.last.Load(context.Background())["codex"]; recorded {
		t.Fatal("略過的版本不記成已通知")
	}
	src.mu.Lock()
	src.idle = map[string]bool{}
	src.mu.Unlock()
	c = of(e.tick(w, src), "codex")
	if c == nil || c["notify"] != "update" || c["notified_version"] != "0.160.0" {
		t.Fatalf("登入後下一輪要恢復提示: %v", c)
	}
}

func TestEventsCarryEveryFieldWithExplicitNullsAndAnEmptyHostList(t *testing.T) {
	t.Parallel()
	ev := ItemJSON(BuildStatus("codex", Ok("0.157.0"), nil, nil))
	for _, key := range []string{"kind", "latest_version", "target_version", "source_url", "checked_at", "error", "hosts", "has_update", "notified_version", "auto_update", "text"} {
		if _, ok := ev[key]; !ok {
			t.Errorf("event lacks %s: %v", key, ev)
		}
	}
	if hosts, ok := ev["hosts"].([]any); !ok || len(hosts) != 0 {
		t.Fatalf("hosts must be an empty list, not null: %v", ev["hosts"])
	}
	h := host0(ItemJSON(BuildStatus("codex", Ok("0.157.0"), []Disk{disk("local", "codex-cli 0.156.0")}, nil)))
	for _, key := range []string{"host", "installed_version", "error", "behind", "in_use"} {
		if _, ok := h[key]; !ok {
			t.Errorf("host lacks %s: %v", key, h)
		}
	}
}

func TestLastNotifiedFileSurvivesGarbageAndIsWrittenThroughThePort(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), LastFile)
	last := FileLast{FS: localfs.New(), Path: path}
	if got := last.Load(ctx); len(got) != 0 {
		t.Fatalf("a missing file is empty: %v", got)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := last.Load(ctx); len(got) != 0 {
		t.Fatalf("an unreadable file is empty: %v", got)
	}
	if err := last.Save(ctx, map[string]string{"claude": "2.1.283"}); err != nil {
		t.Fatal(err)
	}
	if got := last.Load(ctx); got["claude"] != "2.1.283" {
		t.Fatalf("%v", got)
	}
	if LastPath("/data") != "/data/upstream-update.last.json" {
		t.Fatal(LastPath("/data"))
	}
}

func TestConstantsAndWordingMatchTheRustSource(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../crates/am-base/src/upstream_update.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, want := range []string{
		`pub const NPM_CLAUDE_LATEST: &str = "` + NpmClaudeLatest + `";`,
		`const NPM_CLAUDE_PAGE: &str = "` + npmClaudePage + `";`,
		`const CODEX_RELEASES_PAGE: &str = "` + codexReleasesPage + `";`,
		`const HERDR_RELEASES_PAGE: &str = "` + herdrReleasesPage + `";`,
		`pub const HERDR_RELEASES_API: &str = "` + HerdrReleasesAPI + `";`,
		`pub const GROK_STABLE_URL: &str = "` + GrokStableURL + `";`,
		`pub const GROK_UPDATE_COMMAND: &str = "` + GrokUpdateCommand + `";`,
		`pub const AGY_MANIFEST_BASE: &str = "` + AgyManifestBase + `";`,
		`pub const KINDS: [&str; 6] = ["claude", "codex", "herdr", "grok", "agy", "muse"];`,
		`pub const SWEEP: Duration = Duration::from_secs(600);`,
		`const UPSTREAM_TTL: Duration = Duration::from_secs(3600);`,
		`pub const LAST_FILE: &str = "` + LastFile + `";`,
		`pub const CLAUDE_NOTICE_PREFIX: &str = "` + ClaudeNoticePrefix + `";`,
		`pub const CLAUDE_INTERRUPT_HOOK_MIN: &str = "` + ClaudeInterruptHookMin + `";`,
		`app.emit("upstream_update", ev.clone()).await;`,
		`format!("{CLAUDE_NOTICE_PREFIX} {from} → {to}，需安裝後重啟")`,
		`format!("{CLAUDE_NOTICE_PREFIX} {to}，需安裝後重啟")`,
		`format!("claude 有新版 {disk}（這個 run 跑的是 {running}），已安裝，重啟套用")`,
		"format!(\"herdr 上游有新版 {latest}（{}）：更新會重啟 herdr server，所有 bot 中斷約 1 分鐘後自動接回\"",
		"format!(\"grok 上游有新版 {latest}（{}）：到那台主機執行 `{GROK_UPDATE_COMMAND}`（官方升級指令，這裡不代裝）；跑著的 grok bot 要重啟才會換版\"",
		"format!(\"agy 上游有新版 {latest}（{}）：到設定頁「更新檢查」按更新（官方 manifest＋sha512 驗證，不跑 install.sh）；跑著的 agy bot 不會被打斷，重啟才會換版\"",
		"format!(\"muse 上游有新版 {latest}（{}）：由 AG Man 安裝（`{}`，下載約 450 MB）；跑著的 muse bot 不會自己換版，裝好後重啟才換\"",
		`"muse" => "muse-stable channel",`,
		"format!(\"{} 上游有新版 {latest}（{}）：需先安裝，裝好才會出現「重啟套用」\"",
		"format!(\"claude 需安裝 {target}（{}）：需安裝到共同版本，裝到每台都相同後才會出現「重啟套用」。指令：`claude install {target}`\"",
		"format!(\"查 {} 上游最新版失敗（{from}）：{}\"",
		"format!(\"`{kind} --version` 回了「{line}」，看不出版本\")",
		`"x.ai 的 grok 發佈位置"`, `"agy 官方 manifest"`, `"讀取失敗"`, `"未知原因"`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Rust changed, update the Go side: %s", want)
		}
	}
	if Sweep != 600*time.Second || upstreamTTL != time.Hour || EventKind != "upstream_update" {
		t.Fatal("a constant drifted from the Rust value")
	}
	if got := ClaudeInstalledText("2.1.284", "2.1.281"); got != "claude 有新版 2.1.284（這個 run 跑的是 2.1.281），已安裝，重啟套用" {
		t.Fatal(got)
	}
	if to, ok := ClaudeInstalledTo(ClaudeInstalledText("2.1.284", "2.1.281")); !ok || to != "2.1.284" {
		t.Fatalf("%q, %v", to, ok)
	}
	if to, ok := ClaudePendingTo(ClaudePendingText(sp("2.1.281"), "2.1.284")); !ok || to != "2.1.284" {
		t.Fatalf("%q, %v", to, ok)
	}
	if _, ok := ClaudePendingTo(ClaudeInstalledText("2.1.284", "2.1.281")); ok {
		t.Fatal("an installed notice has no pending target")
	}
	if _, ok := ClaudeInstalledTo("codex 有新版 0.1.0，已安裝，重啟套用"); ok {
		t.Fatal("a codex notice is not a claude notice")
	}
}
