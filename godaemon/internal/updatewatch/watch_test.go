package updatewatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

func sp(s string) *string { return &s }

func val(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestANewerVersionOnDiskIsAnUpdateWaitingForARestart(t *testing.T) {
	t.Parallel()
	n, ok := VersionNotice("2.1.269", "2.1.267")
	if !ok || !strings.Contains(n, "2.1.269") || !strings.Contains(n, "2.1.267") {
		t.Fatalf("兩個版本都要寫出來：%q", n)
	}
	if n != "磁碟上已是 2.1.269（這個 run 跑的是 2.1.267）· 重啟套用" {
		t.Fatal(n)
	}
}

func TestSameOrOlderOnDiskIsNotAnUpdate(t *testing.T) {
	t.Parallel()
	for _, disk := range []string{"2.1.267", "2.1.266"} {
		if _, ok := VersionNotice(disk, "2.1.267"); ok {
			t.Errorf("%s", disk)
		}
	}
}

func TestVersionsCompareNumericallyNotAsStrings(t *testing.T) {
	t.Parallel()
	if _, ok := VersionNotice("2.1.10", "2.1.9"); !ok {
		t.Fatal("2.1.10 > 2.1.9")
	}
	if _, ok := VersionNotice("2.1.9", "2.1.10"); ok {
		t.Fatal("2.1.9 < 2.1.10")
	}
}

func TestUnparsableVersionsAreSilent(t *testing.T) {
	t.Parallel()
	if _, ok := VersionNotice("", "2.1.267"); ok {
		t.Fatal("empty disk")
	}
	if _, ok := VersionNotice("2.1.269", "unknown"); ok {
		t.Fatal("unknown running")
	}
}

func TestRunningVersionComesFromTheStatuslinePayload(t *testing.T) {
	t.Parallel()
	if v, ok := RunningVersion(sp(`{"version":"2.1.267 (Claude Code)","model_name":"Opus"}`)); !ok || v != "2.1.267" {
		t.Fatalf("%q", v)
	}
	if _, ok := RunningVersion(sp(`{"model_name":"Opus"}`)); ok {
		t.Fatal("no version field")
	}
	if _, ok := RunningVersion(nil); ok {
		t.Fatal("no status")
	}
}

const liveSeed = `
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/x','x','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('alive','p1','alive','claude','k1','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,deleted_at,created_at) VALUES('del-stopping','p1','s','claude','k2','2020-01-01T00:00:00.000Z','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,deleted_at,created_at) VALUES('del-stopped','p1','d','claude','k3','2020-01-01T00:00:00.000Z','t');
INSERT INTO runs(id,bot_id,state,started_at) VALUES('r-stopping','del-stopping','stopping','t');
INSERT INTO runs(id,bot_id,state,started_at) VALUES('r-stopped','del-stopped','exited','t');
`

func TestASoftDeletedBotThatIsStillStoppingKeepsItsProcessState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := testdb.ShadowStore(t, liveSeed)
	live, err := LiveBotIDs(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(live, "alive") || !slices.Contains(live, "del-stopping") || slices.Contains(live, "del-stopped") {
		t.Fatalf("軟刪了、停機還沒完成要留；停完很久的清: %v", live)
	}
	if err := store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET state = 'exited' WHERE id = 'r-stopping'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if live, _ := LiveBotIDs(ctx, store); slices.Contains(live, "del-stopping") {
		t.Fatal("停機結束後下一輪才清")
	}
}

func TestARecentlyRetiredBotStaysInTheLiveSetForAWhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := fmt.Sprintf(`
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/x','x','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,deleted_at,created_at) VALUES('ret-recent','p1','r','claude','k1','%s','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,deleted_at,created_at) VALUES('ret-old','p1','o','claude','k2','%s','t');
`, db.IsoIn(-120), db.IsoIn(-RetiredKeepSecs-60))
	store, _ := testdb.ShadowStore(t, seed)
	live, err := LiveBotIDs(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(live, "ret-recent") || slices.Contains(live, "ret-old") {
		t.Fatalf("兩分鐘前退役留著，超過保留時間清: %v", live)
	}
}

const codexMenu = ">_ OpenAI Codex (v0.154.0)\n\n✨ Update available! 0.154.0 -> 0.155.1\n\n› 1. Update now (runs `npm install -g @openai/codex`)\n  2. Skip\n  3. Skip until next version\n"

type env struct {
	t        *testing.T
	store    *db.CoreStore
	mu       sync.Mutex
	screens  map[string]string
	disk     map[string]string
	gen      map[string]uint64
	probes   int
	observed []string
	retained [][]string
	bots     []string
	target   map[string]string
	disks    *DiskVersions
	w        *Watcher

	beforeWrite func()
}

func newEnv(t *testing.T, seed string) *env {
	store, _ := testdb.ShadowStore(t, `INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/x','x','local','t');`+seed)
	e := &env{t: t, store: store, screens: map[string]string{}, disk: map[string]string{}, gen: map[string]uint64{"local": 1}, target: map[string]string{}}
	e.disks = &DiskVersions{
		Fence: func(_ context.Context, host string) (ports.HostFence, bool) {
			e.mu.Lock()
			defer e.mu.Unlock()
			g, ok := e.gen[host]
			return ports.HostFence{HostID: ports.HostID(host), Generation: g}, ok
		},
		IsCurrent: func(_ context.Context, f ports.HostFence) bool {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.gen[string(f.HostID)] == f.Generation
		},
		Probe: func(_ context.Context, host, kind string) (string, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.probes++
			v, ok := e.disk[kind+"@"+host]
			if !ok {
				return "", errors.New("timeout")
			}
			return v, nil
		},
	}
	w, err := New(Deps{
		Store: store,
		Disk:  e.disks,
		RunIfCurrent: func(ctx context.Context, f ports.HostFence, fn func(context.Context) error) (bool, error) {
			if e.beforeWrite != nil {
				e.beforeWrite()
			}
			if !e.disks.IsCurrent(ctx, f) {
				return false, nil
			}
			return true, fn(ctx)
		},
		ReadPane: func(_ context.Context, run db.Run, _ int) (string, bool) {
			e.mu.Lock()
			defer e.mu.Unlock()
			s, ok := e.screens[*run.PaneID]
			return s, ok
		},
		Observe: func(_ context.Context, run db.Run, kind, _ string) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.observed = append(e.observed, kind+":"+run.ID)
		},
		RetainRuns: func(_ context.Context, active []string) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.retained = append(e.retained, active)
		},
		RetainBots: func(context.Context, []string) {},
		BotHost: func(ctx context.Context, botID string) (string, error) {
			var host string
			err := store.Read(func(q db.CoreConn) error {
				var err error
				host, err = db.BotHost(ctx, q, botID)
				return err
			})
			return host, err
		},
		ClaudeTarget: func(host string) (string, bool) {
			e.mu.Lock()
			defer e.mu.Unlock()
			v, ok := e.target[host]
			return v, ok
		},
		BotStatus: func(_ context.Context, bot string) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.bots = append(e.bots, bot)
		},
		MuseVersion: func(context.Context, db.Run) (*string, error) { return nil, nil },
		MuseJobs:    func(context.Context, db.Run) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.w = w
	return e
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), sql, args...)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) bot(id, kind string) {
	e.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES(?,'p1',?,?,?,'t')", id, id, kind, "k-"+id)
	e.exec("INSERT INTO runs(id,bot_id,state,pane_id,started_at) VALUES(?,?,'running',?,'t')", "r-"+id, id, "pane-"+id)
}

func (e *env) set(key, v string, m map[string]string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	m[key] = v
}

func (e *env) seedDisk(host, kind string, v *string) {
	e.mu.Lock()
	g := e.gen[host]
	e.mu.Unlock()
	e.disks.Seed(host, kind, ports.HostFence{HostID: ports.HostID(host), Generation: g}, v)
}

func (e *env) notice(run string) *string {
	var n *string
	err := e.store.Read(func(q db.CoreConn) error {
		r, err := db.Fetch[db.Run](context.Background(), q, run)
		if err == nil && r != nil {
			n = r.UpdateNotice
		}
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) sweep() { e.w.Round(context.Background()) }

func TestACodexRunGetsAPendingNoticeThatSaysItMustBeInstalledFirst(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.bot("cx-pending", "codex")
	e.set("pane-cx-pending", codexMenu, e.screens)
	e.seedDisk("local", "codex", sp("codex-cli 0.154.0"))
	e.sweep()
	n := val(e.notice("r-cx-pending"))
	if !strings.Contains(n, "0.154.0") || !strings.Contains(n, "0.155.1") || !strings.Contains(n, "需安裝後重啟") {
		t.Fatal(n)
	}
	if !reflect.DeepEqual(e.bots, []string{"cx-pending"}) {
		t.Fatalf("a written notice announces bot status once: %v", e.bots)
	}
}

func TestClaudeUpstreamUpdateStaysVisibleUntilThatHostHasTheTargetVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.bot("claude-upstream", "claude")
	e.set("pane-claude-upstream", "› conversation\n", e.screens)
	e.exec("UPDATE runs SET status_json=? WHERE id='r-claude-upstream'", `{"version":"2.1.281 (Claude Code)"}`)
	e.seedDisk("local", "claude", sp("2.1.281 (Claude Code)"))
	e.set("local", "2.1.284", e.target)
	e.sweep()
	pending := val(e.notice("r-claude-upstream"))
	if !strings.Contains(pending, "2.1.284") || !strings.Contains(pending, "需安裝") {
		t.Fatalf("上游比磁碟新時要持續顯示安裝提示: %s", pending)
	}
	e.seedDisk("local", "claude", sp("2.1.284 (Claude Code)"))
	e.sweep()
	installed := val(e.notice("r-claude-upstream"))
	if !strings.Contains(installed, "已是 2.1.284") || !strings.Contains(installed, "重啟套用") || strings.Contains(installed, "需安裝") {
		t.Fatalf("裝到目標後改成重啟套用提示: %s", installed)
	}
}

func TestAnUnreadableDiskVersionDoesNotMarkAClaudeRunAlreadyOnTheTargetAsNeedingInstall(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.bot("claude-unreadable", "claude")
	e.set("pane-claude-unreadable", "› conversation\n", e.screens)
	e.exec("UPDATE runs SET status_json=? WHERE id='r-claude-unreadable'", `{"version":"2.1.284 (Claude Code)"}`)
	e.seedDisk("local", "claude", nil)
	e.set("local", "2.1.284", e.target)
	e.sweep()
	if n := e.notice("r-claude-unreadable"); n != nil {
		t.Fatalf("跑著的已是目標版，不該出現需安裝: %s", *n)
	}
	e.exec("UPDATE runs SET status_json=? WHERE id='r-claude-unreadable'", `{"version":"2.1.281 (Claude Code)"}`)
	e.sweep()
	if n := val(e.notice("r-claude-unreadable")); !strings.Contains(n, "需安裝") {
		t.Fatalf("跑著的落後時要提示: %s", n)
	}
}

func TestAnUnreadableDiskVersionKeepsAClaudeRestartNotice(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.bot("claude-keep", "claude")
	e.set("pane-claude-keep", "› conversation\n", e.screens)
	waiting, _ := VersionNotice("2.1.284 (Claude Code)", "2.1.281")
	e.exec("UPDATE runs SET status_json=?, update_notice=? WHERE id='r-claude-keep'", `{"version":"2.1.281 (Claude Code)"}`, waiting)
	e.seedDisk("local", "claude", nil)
	e.sweep()
	if n := val(e.notice("r-claude-keep")); n != waiting {
		t.Fatalf("磁碟讀不到時不清掉重啟套用: %s", n)
	}
	e.set("local", "2.1.284", e.target)
	e.sweep()
	if n := val(e.notice("r-claude-keep")); n != waiting {
		t.Fatalf("也不改成需安裝: %s", n)
	}
}

func TestANoticeWrittenDuringTheSweepIsNotOverwrittenByTheStaleSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t, "")
	e.bot("claude-stale", "claude")
	e.set("pane-claude-stale", "› conversation\n", e.screens)
	e.exec("UPDATE runs SET status_json=? WHERE id='r-claude-stale'", `{"version":"2.1.281 (Claude Code)"}`)
	e.seedDisk("local", "claude", sp("2.1.281 (Claude Code)"))
	e.set("local", "2.1.284", e.target)
	runs, err := e.w.activeRuns(ctx)
	if err != nil || len(runs) != 1 || runs[0].UpdateNotice != nil {
		t.Fatalf("%+v, %v", runs, err)
	}
	installed := upstreamupdate.ClaudeInstalledText("2.1.284", "2.1.281")
	e.exec("UPDATE runs SET update_notice=? WHERE id='r-claude-stale'", installed)
	e.w.SweepRuns(ctx, runs, nil)
	if n := val(e.notice("r-claude-stale")); n != installed {
		t.Fatalf("舊快照不能把剛裝好的蓋回需安裝: %s", n)
	}
	if len(e.bots) != 0 {
		t.Fatalf("a lost compare-and-set announces nothing: %v", e.bots)
	}
}

func TestAnInstalledClaudeNoticeSurvivesASweepWithoutARunningVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.bot("claude-installed", "claude")
	e.set("pane-claude-installed", "› conversation\n", e.screens)
	e.exec("UPDATE runs SET status_json = NULL, update_notice = ? WHERE id = 'r-claude-installed'", upstreamupdate.ClaudeInstalledText("2.1.284", "2.1.281"))
	e.seedDisk("local", "claude", sp("2.1.284 (Claude Code)"))
	e.sweep()
	if n := val(e.notice("r-claude-installed")); !strings.Contains(n, "已安裝") || !strings.Contains(n, "重啟套用") {
		t.Fatalf("run 版本讀不到時，已安裝的重啟提示仍須持續存在: %s", n)
	}
}

func TestWhenThePromptLeavesTheScreenTheNoticeStaysUntilTheDiskHasTheNewVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.bot("cx-leaves", "codex")
	e.set("pane-cx-leaves", codexMenu, e.screens)
	e.seedDisk("local", "codex", sp("codex-cli 0.154.0"))
	e.sweep()
	pending := e.notice("r-cx-leaves")
	e.set("pane-cx-leaves", "› a long conversation now\n", e.screens)
	e.sweep()
	if !reflect.DeepEqual(e.notice("r-cx-leaves"), pending) {
		t.Fatal("提示被推掉不代表新版不存在")
	}
	e.seedDisk("local", "codex", sp("codex-cli 0.155.1"))
	e.sweep()
	if n := val(e.notice("r-cx-leaves")); !strings.Contains(n, "已安裝") || !strings.Contains(n, "重啟套用") || strings.Contains(n, "需安裝") {
		t.Fatal(n)
	}
}

func TestACodexRunWithNoPromptAtAllIsNoticedByTheVersionComparison(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.bot("cx-banner", "codex")
	e.set("pane-cx-banner", ">_ OpenAI Codex (v0.150.0)\n› hello\n", e.screens)
	e.seedDisk("local", "codex", sp("codex-cli 0.150.0"))
	e.sweep()
	if n := e.notice("r-cx-banner"); n != nil {
		t.Fatal(*n)
	}
	e.set("pane-cx-banner", "› later, the banner is gone\n", e.screens)
	e.seedDisk("local", "codex", sp("codex-cli 0.151.2"))
	e.sweep()
	if n := val(e.notice("r-cx-banner")); !strings.Contains(n, "0.151.2") || !strings.Contains(n, "0.150.0") {
		t.Fatalf("版本比對補位: %s", n)
	}
}

func TestTheCodexTargetComesFromTheTriageLedger(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.bot("cx-ledger", "codex")
	e.set("pane-cx-ledger", "› hi\n", e.screens)
	e.exec("INSERT INTO release_triage (kind, version, status, created_at, updated_at) VALUES ('codex','0.157.0','empty','t','t'),('codex','0.99.0','empty','t','t'),('codex','junk','empty','t','t'),('claude','9.9.9','empty','t','t')")
	e.seedDisk("local", "codex", sp("codex-cli 0.155.1"))
	e.sweep()
	if n := val(e.notice("r-cx-ledger")); n != "codex 有新版 0.155.1 → 0.157.0，需安裝後重啟" {
		t.Fatalf("the newest stable ledger version of codex is the target: %s", n)
	}
}

func TestARepointedHostDoesNotUseTheOldDiskVersionCacheForUpdateNotices(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.bot("watch", "claude")
	e.set("pane-watch", "❯ hello\n", e.screens)
	e.exec("UPDATE runs SET status_json = ? WHERE id = 'r-watch'", `{"version":"2.1.0 (Claude Code)"}`)
	e.set("claude@local", "2.2.0", e.disk)
	e.sweep()
	if n := val(e.notice("r-watch")); !strings.Contains(n, "2.2.0") {
		t.Fatalf("A 版本要進入 notice：%s", n)
	}
	if e.probes != 1 {
		t.Fatalf("probes = %d", e.probes)
	}
	e.sweep()
	if e.probes != 1 {
		t.Fatalf("the cached version is reused within the TTL: %d", e.probes)
	}
	e.set("claude@local", "2.0.0", e.disk)
	e.mu.Lock()
	e.gen["local"] = 2
	e.mu.Unlock()
	e.sweep()
	if e.probes != 2 {
		t.Fatalf("B 必須在 TTL 到期前重新讀版本: %d", e.probes)
	}
	if n := e.notice("r-watch"); n != nil {
		t.Fatalf("B 的舊版本不可沿用 A 的 update_notice: %s", *n)
	}
}

func TestADiskVersionFromASupersededHostIsDropped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t, "")
	e.set("codex@local", "codex-cli 0.155.1", e.disk)
	stale := e.disks.Probe
	e.disks.Probe = func(ctx context.Context, host, kind string) (string, error) {
		e.mu.Lock()
		e.gen["local"]++
		e.mu.Unlock()
		return stale(ctx, host, kind)
	}
	if _, ok := e.disks.Get(ctx, "local", "codex"); ok {
		t.Fatal("a version read across a host change must be dropped")
	}
	if _, ok := e.disks.Get(ctx, "nowhere", "codex"); ok {
		t.Fatal("an unknown host has no observation")
	}
	now := time.Unix(1000, 0)
	e.disks.Probe = stale
	e.disks.Mono = func() time.Time { return now }
	e.disks.Forget("local", "codex")
	if o, ok := e.disks.Get(ctx, "local", "codex"); !ok || val(o.Version) != "codex-cli 0.155.1" {
		t.Fatalf("%+v", o)
	}
	probes := e.probes
	now = now.Add(DiskVersionTTL)
	e.disks.Get(ctx, "local", "codex")
	if e.probes != probes+1 {
		t.Fatal("an expired entry is read again")
	}
}

func TestAFailedActiveRunListingKeepsPerRunState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t, "")
	e.w.SweepRuns(ctx, nil, errors.New("db is locked"))
	if len(e.retained) != 0 {
		t.Fatalf("讀失敗不清帳: %v", e.retained)
	}
	e.w.SweepRuns(ctx, []db.Run{}, nil)
	if !reflect.DeepEqual(e.retained, [][]string{{}}) {
		t.Fatalf("成功列舉出空清單才清: %v", e.retained)
	}
}

func TestEveryRunningAgentPaneIsObservedButOnlyClaudeAndCodexGetNotices(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	for _, k := range []string{"claude", "codex", "grok", "agy", "claude-api"} {
		e.bot("k-"+k, k)
		e.set("pane-k-"+k, "› hi\n", e.screens)
	}
	e.exec("UPDATE runs SET state = 'starting' WHERE id = 'r-k-claude'")
	e.set("codex@local", "codex-cli 0.1.0", e.disk)
	e.sweep()
	slices.Sort(e.observed)
	if !reflect.DeepEqual(e.observed, []string{"agy:r-k-agy", "codex:r-k-codex", "grok:r-k-grok"}) {
		t.Fatalf("only running claude/codex/grok/agy runs are observed: %v", e.observed)
	}
	if e.probes != 1 {
		t.Fatalf("grok and agy do not read a disk version: %d", e.probes)
	}
}

func TestSQLAndWordingMatchTheRustSources(t *testing.T) {
	t.Parallel()
	base, err := os.ReadFile("../../../crates/am-base/src/update_watch.rs")
	if err != nil {
		t.Fatal(err)
	}
	runner, err := os.ReadFile("../../../daemon/src/runners/update_watch.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), `"`+sqlLiveBotIDs+`",`) {
		t.Fatalf("live_bot_ids SQL drifted:\n%s", sqlLiveBotIDs)
	}
	for _, want := range []string{
		"pub const SWEEP: Duration = Duration::from_secs(30);",
		"pub const DISK_VERSION_TTL: Duration = Duration::from_secs(300);",
		"pub const RETIRED_KEEP_SECS: i64 = 30 * 60;",
		`format!("磁碟上已是 {disk}（這個 run 跑的是 {running}）· 重啟套用")`,
	} {
		if !strings.Contains(string(base), want) {
			t.Errorf("am-base update_watch changed: %s", want)
		}
	}
	joined := regexp.MustCompile(`\s+`).ReplaceAllString(string(runner), " ")
	for _, want := range []string{
		`"` + sqlSetNotice + `"`,
		`"update watcher", SWEEP, SWEEP,`,
		`client.pane_read(&pane, "visible", 60)`,
		`client.pane_read(&pane, "visible", 80)`,
		`matches!(b.kind.as_str(), "claude" | "codex" | "grok" | "agy"`,
		`n.contains("重啟套用") && !n.contains("需安裝")`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("runner update_watch changed: %s", want)
		}
	}
	ledger, err := os.ReadFile("../../../crates/am-base/src/release_triage/ledger.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ledger), `"`+sqlTriageVersions+`"`) {
		t.Fatal("max_version SQL drifted")
	}
	if Sweep != 30*time.Second || DiskVersionTTL != 300*time.Second || RetiredKeepSecs != 1800 {
		t.Fatal("a constant drifted")
	}
}

func TestWatcherRefusesMissingDependenciesAndStopsWithItsContext(t *testing.T) {
	t.Parallel()
	if _, err := New(Deps{}); err == nil {
		t.Fatal("must refuse")
	}
	e := newEnv(t, "")
	if e.w.every != Sweep {
		t.Fatal(e.w.every)
	}
	e.w.every = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.w.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("must stop")
	}
	if len(e.retained) != 0 {
		t.Fatal("no round may run before the first period")
	}
}

func TestAHostThatReconnectedBeforeTheWriteGetsNoNotice(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.bot("cx", "codex")
	e.set("pane-cx", codexMenu, e.screens)
	e.seedDisk("local", "codex", sp("codex-cli 0.154.0"))
	e.beforeWrite = func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.gen["local"]++
	}
	e.sweep()
	if n := e.notice("r-cx"); n != nil || len(e.bots) != 0 {
		t.Fatalf("a notice judged on the old host generation must not be written: %s %v", val(n), e.bots)
	}
	e.beforeWrite = nil
	e.set("codex@local", "codex-cli 0.154.0", e.disk)
	e.sweep()
	if e.notice("r-cx") == nil {
		t.Fatal("the next round writes it for the new generation")
	}
}

func TestANoticeGoesOnlyToTheRunWhoseScreenShowedIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	for _, id := range []string{"cx", "other"} {
		e.bot(id, "codex")
	}
	e.set("pane-cx", codexMenu, e.screens)
	e.set("pane-other", "› hi\n", e.screens)
	e.seedDisk("local", "codex", nil)
	e.sweep()
	if e.notice("r-cx") == nil || e.notice("r-other") != nil || !reflect.DeepEqual(e.bots, []string{"cx"}) {
		t.Fatalf("cx=%s other=%s announced=%v", val(e.notice("r-cx")), val(e.notice("r-other")), e.bots)
	}
}

func TestARoundPrunesWithEveryActiveRunBeforeItReadsAnyPane(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	lines := map[string]int{}
	var order []string
	e.w.d.RetainRuns = func(_ context.Context, active []string) {
		slices.Sort(active)
		order = append(order, "retain "+strings.Join(active, ","))
	}
	e.w.d.ReadPane = func(_ context.Context, run db.Run, n int) (string, bool) {
		order = append(order, "read")
		lines[run.BotID] = n
		return "", false
	}
	for _, k := range []string{"claude", "codex", "grok", "agy"} {
		e.bot(k, k)
	}
	e.bot("starting", "claude")
	e.exec("UPDATE runs SET state='starting' WHERE id='r-starting'")
	e.sweep()
	if len(order) != 5 || order[0] != "retain r-agy,r-claude,r-codex,r-grok,r-starting" {
		t.Fatalf("a run that is still starting keeps its state, and pruning comes first: %v", order)
	}
	if !reflect.DeepEqual(lines, map[string]int{"claude": 80, "codex": 80, "grok": 60, "agy": 60}) {
		t.Fatalf("lines read = %v", lines)
	}
}
