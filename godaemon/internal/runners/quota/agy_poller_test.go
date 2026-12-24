package quota

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quotaagy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const agyUsageJSON = `{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.98,"reset_time":"2026-10-11T15:39:29Z"},{"id":"gemini-5h","window":"five_hour","remaining_fraction":0.23,"reset_time":"2026-10-05T15:00:00Z"}]}]}}}`

func agyScreen(body string, rc int) string {
	return quotaagy.PaneBegin + "\n" + body + "\n" + quotaagy.PaneDone + strconv.Itoa(rc) + "\n"
}

type agyStore struct {
	mu      sync.Mutex
	set     map[string]qm.Quota
	forgets int
}

func (s *agyStore) SetFenced(host, base string, q qm.Quota, _ *qm.Fence) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set[qm.QuotaKey(host, base)] = q
	return nil
}

func (s *agyStore) Get(k string) (qm.Quota, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.set[k]
	return q, ok
}

func (s *agyStore) Forget(k string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgets++
	delete(s.set, k)
}

type agyFixture struct {
	d          *AgyDeps
	h          *recordingPane
	exec       *agyExec
	store      *agyStore
	tools      toolsMap
	gen        uint64
	emitted    int
	detects    int
	detectErrs []error
	idLogins   []string
	token      *bool
}

type agyPollFences struct{ f *agyFixture }

func (a agyPollFences) Fence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: host, Generation: a.f.gen}, nil
}

func (a agyPollFences) IsCurrent(_ context.Context, fence ports.HostFence) (bool, error) {
	return fence.Generation == a.f.gen, nil
}

func (agyPollFences) Home(context.Context, ports.HostFence) (string, error) { return "/Users/me", nil }

type agyPollClients struct{ pane ProbePane }

func (c agyPollClients) ClientForFence(context.Context, string, ports.HostFence) (ProbePane, error) {
	return c.pane, nil
}

func (agyPollClients) PortMode() ports.Mode { return ports.ModeReplay }

func (agyPollClients) ProbeTag(context.Context, string) (string, bool) { return "", false }

type agyToken struct{ f *agyFixture }

func (a agyToken) TokenPresent(context.Context, ports.HostFence) *bool { return a.f.token }

type agyHostList []string

func (l agyHostList) PollableHosts(context.Context) []string { return l }

func (f *agyFixture) watcher() *AgyLoginWatcher {
	r := AgyLoginRefresh{Deps: *f.d}
	return NewAgyLoginWatcher(r, agyPollFences{f}, r, agyToken{f}, agyHostList{"m4p"}, portstest.NewFakeClock(0))
}

func newAgyFixture(t *testing.T, loggedIn *bool) *agyFixture {
	t.Helper()
	path := "/Users/me/.local/bin/agy"
	marked, pane := markedEnv()
	f := &agyFixture{h: &recordingPane{fakeProbePane: pane}, exec: &agyExec{}, store: &agyStore{set: map[string]qm.Quota{}}, gen: 1}
	info := func() tools.HostTools {
		return tools.HostTools{Tools: map[string]tools.ToolInfo{"agy": {Installed: true, Path: &path, LoggedIn: loggedIn}}, Identities: map[string]tools.IdentityInfo{}}
	}
	f.tools = toolsMap{"m4p": info(), "local": info()}
	current := func(fence ports.HostFence) bool { return fence.Generation == f.gen }
	f.d = &AgyDeps{
		Fence: func(_ context.Context, h string) (*ports.HostFence, error) {
			return &ports.HostFence{HostID: ports.HostID(h), Generation: f.gen}, nil
		},
		IsCurrent: func(_ context.Context, fence ports.HostFence) bool { return current(fence) },
		RunIfCurrent: func(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error) {
			if !current(fence) {
				return false, nil
			}
			return true, fn(ctx)
		},
		Tools: f.tools,
		Detect: func(_ context.Context, h string) error {
			f.detects++
			if len(f.detectErrs) > 0 {
				e := f.detectErrs[0]
				f.detectErrs = f.detectErrs[1:]
				return e
			}
			return nil
		},
		Home:               func(context.Context, ports.HostFence) (string, error) { return "/Users/me", nil },
		Probes:             NewAgyProbes(f.exec, agyPollFences{f}, agyPollClients{f.h}, marked, &nopLocks{}),
		Identities:         func(context.Context, string) []tools.Identity { return nil },
		KindDisabled:       func(context.Context, string) bool { return false },
		DisabledIdentities: func(context.Context, string) []string { return nil },
		Store:              f.store,
		SetLoggedInQuiet: func(_ context.Context, h string, _ ports.HostFence, li bool) bool {
			ht := f.tools[h]
			t := ht.Tools["agy"]
			if t.LoggedIn != nil && *t.LoggedIn == li {
				return false
			}
			v := li
			t.LoggedIn = &v
			ht.Tools["agy"] = t
			return true
		},
		RecordIdentityLogin: func(_ context.Context, _, name string, _ ports.HostFence, _ bool) bool {
			f.idLogins = append(f.idLogins, name)
			return true
		},
		EmitHostChanged: func(context.Context, ports.HostFence) { f.emitted++ },
		Errors:          quotaagy.NewProbeErrors(),
		Backoff:         NewFencedCooldowns(nil),
		AuthDenied:      NewFencedCooldowns(nil),
		Locks:           NewHostProbeLocks(),
		Sleep:           func(context.Context, time.Duration) error { return nil },
		Now:             func() time.Time { return time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC) },
	}
	return f
}

func (f *agyFixture) flag() *bool { return f.tools["m4p"].Tools["agy"].LoggedIn }

func TestARemoteAgyProbeRunsInAPaneAndStoresBothGeminiWindows(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	f.h.screen = agyScreen(agyUsageJSON, 0)
	ok, err := f.d.RefreshAgy(context.Background(), "m4p")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	q, has := f.store.Get("m4p/agy")
	if !has || q.FiveHour == nil || q.SevenDay == nil {
		t.Fatal(q)
	}
	if _, local := f.store.Get("agy"); local {
		t.Fatal("遠端的讀數不能落在本機那格")
	}
	if len(f.h.creates) != 1 || f.h.creates[0]["cwd"] != "/Users/me" || len(f.h.labels()) != 0 {
		t.Fatal(f.h.creates, f.h.labels())
	}
	if f.flag() == nil || !*f.flag() {
		t.Fatal("flag stays logged in")
	}
	if _, has := f.d.Errors.Get("m4p"); has {
		t.Fatal("no error")
	}
}

func TestAuthenticationRequiredInTheAgyPaneMarksLoggedOutAtOnce(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	f.h.screen = quotaagy.PaneBegin + "\nAuthentication required. Please visit the URL to log in\nhttps://accounts.example/x\n"
	_, err := f.d.RefreshAgy(context.Background(), "m4p")
	if err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Fatal(err)
	}
	if f.flag() == nil || *f.flag() || f.emitted != 1 || len(f.h.labels()) != 0 {
		t.Fatal(f.flag(), f.emitted, f.h.labels())
	}
	if _, has := f.d.Errors.Get("m4p"); has {
		t.Fatal("未登入由旗標表達，不另記額度錯誤")
	}
	yesTok := true
	f.token = &yesTok
	before := len(f.h.creates)
	f.watcher().Once(context.Background(), "m4p")
	if len(f.h.creates) != before {
		t.Fatal("登入偵測冷卻期內不再開 pane")
	}
}

func TestAnAgyProbeThatTimesOutKeepsLoggedInAndReportsWhyUntilItRecovers(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	f.h.screen = quotaagy.PaneBegin + "\n"
	_, err := f.d.RefreshAgy(context.Background(), "m4p")
	if err == nil || !strings.Contains(err.Error(), "did not finish") || f.flag() == nil || !*f.flag() {
		t.Fatal(err)
	}
	e, has := f.d.Errors.Get("m4p")
	if !has || e.Reason != "timeout" || !strings.Contains(e.Message, "m4p") || e.At == "" || f.emitted != 1 {
		t.Fatal(e, f.emitted)
	}
	if f.h.calls["pane.send_text"] != 1 || f.h.calls["pane.send_keys"] != 1 {
		t.Fatalf("agy printed its begin marker, so the command is running and is not typed again while waiting: %v", f.h.calls)
	}
	f.h.screen = agyScreen(agyUsageJSON, 0)
	if ok, err := f.d.RefreshAgy(context.Background(), "m4p"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, has := f.d.Errors.Get("m4p"); has || f.emitted != 2 {
		t.Fatal("成功後清掉並推出去", f.emitted)
	}
}

func TestAnUnreadableOrFailingAgyNamesItsReason(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	f.h.screen = agyScreen(`{"status":"SUCCESS"}`, 0)
	_, _ = f.d.RefreshAgy(context.Background(), "m4p")
	if e, _ := f.d.Errors.Get("m4p"); e.Reason != "unreadable" {
		t.Fatal(e)
	}
	f.h.screen = quotaagy.PaneBegin + "\nagy: command not found\n" + quotaagy.PaneDone + "127\n"
	_, err := f.d.RefreshAgy(context.Background(), "m4p")
	if err == nil || !strings.Contains(err.Error(), "exited with 127") {
		t.Fatal(err)
	}
	if e, _ := f.d.Errors.Get("m4p"); e.Reason != "exit" || f.flag() == nil || !*f.flag() {
		t.Fatal(e)
	}
}

func TestAgyBackoffIsBoundToTheHostGeneration(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	ctx := context.Background()
	a := ports.HostFence{HostID: "m4p", Generation: 1}
	f.gen = 2
	b := ports.HostFence{HostID: "m4p", Generation: 2}
	f.d.noteFailure(ctx, "m4p", a)
	if f.d.Backoff.Active("m4p/agy", b) {
		t.Fatal("A 的世代已經不是權威，不寫冷卻")
	}
	f.h.screen = quotaagy.PaneBegin + "\n"
	if _, err := f.d.RefreshIfDue(ctx, "m4p"); err == nil {
		t.Fatal("B 沒有被冷卻：有去探測")
	}
	if !f.d.Backoff.Active("m4p/agy", b) {
		t.Fatal("真正的失敗記冷卻")
	}
	f.d.clearBackoff(ctx, "m4p", a)
	if !f.d.Backoff.Active("m4p/agy", b) {
		t.Fatal("A 的清除不動 B 的冷卻")
	}
	creates := len(f.h.creates)
	if got, err := f.d.RefreshIfDue(ctx, "m4p"); got != nil || err != nil || len(f.h.creates) != creates {
		t.Fatal("冷卻中：這一輪跳過")
	}
	f.gen = 3
	if f.d.Backoff.Active("m4p/agy", ports.HostFence{HostID: "m4p", Generation: 3}) {
		t.Fatal("舊世代的冷卻不屬於重連後的新世代")
	}
}

func TestASupersededAgyDetectionRetriesBrieflyThenReusesOrGivesUpWithoutBackoff(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	delete(f.tools, "m4p")
	path := "/Users/me/.local/bin/agy"
	calls := 0
	f.d.Detect = func(context.Context, string) error {
		calls++
		if calls == 3 {
			f.tools["m4p"] = tools.HostTools{Tools: map[string]tools.ToolInfo{"agy": {Installed: true, Path: &path, LoggedIn: &yes}}}
		}
		return tools.ErrSuperseded
	}
	f.h.screen = agyScreen(agyUsageJSON, 0)
	if ok, err := f.d.RefreshAgy(context.Background(), "m4p"); !ok || err != nil || calls != 3 {
		t.Fatal("並行偵測發布後應沿用快取", ok, err, calls)
	}
	delete(f.tools, "m4p")
	calls = -100
	_, fail := f.d.refreshWithFence(context.Background(), "m4p", ports.HostFence{HostID: "m4p", Generation: f.gen})
	if fail == nil || !fail.Superseded || AgyStartsBackoff(fail.Superseded) {
		t.Fatal("換代不是失敗，不冷卻", fail)
	}
}

func TestALoggedOutAgyIdentityIsForgottenOnceNotOnEveryPoll(t *testing.T) {
	yes, no := true, false
	f := newAgyFixture(t, &yes)
	f.tools["m4p"].Identities["ag3"] = tools.IdentityInfo{Name: "ag3", Kind: "agy", LoggedIn: &no}
	f.store.set["m4p/agy:ag3"] = qm.Quota{}
	f.d.Identities = func(context.Context, string) []tools.Identity {
		return []tools.Identity{{Name: "ag3", Kind: "agy", Env: map[string]string{"HOME": "~/agy-ag3"}}}
	}
	for range 3 {
		f.d.RefreshIdentities(context.Background(), "m4p")
	}
	if _, ok := f.store.Get("m4p/agy:ag3"); ok || f.store.forgets != 1 {
		t.Fatalf("the reading is dropped once and later polls leave the store alone: forgets=%d", f.store.forgets)
	}
}

func TestAgyIdentityProbesUseTheirOwnHomeAndAuthRequiredSkipsTheCooldown(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	no := false
	f.tools["m4p"].Identities["ag3"] = tools.IdentityInfo{Name: "ag3", Kind: "agy", LoggedIn: &no}
	f.store.set["m4p/agy:ag3"] = qm.Quota{}
	f.d.Identities = func(context.Context, string) []tools.Identity {
		return []tools.Identity{
			{Name: "ag0", Kind: "agy", Env: map[string]string{}},
			{Name: "ag1", Kind: "agy", Env: map[string]string{"HOME": "~/agy-ag1"}},
			{Name: "ag3", Kind: "agy", Env: map[string]string{"HOME": "~/agy-ag3"}},
		}
	}
	f.h.screen = agyScreen(agyUsageJSON, 0)
	f.d.RefreshIdentities(context.Background(), "m4p")
	if _, ok := f.store.Get("m4p/agy:ag1"); !ok || len(f.h.creates) != 1 {
		t.Fatal("ag1 探一次，ag0 共用預設帳號不另探", f.h.creates)
	}
	if _, ok := f.store.Get("m4p/agy:ag3"); ok {
		t.Fatal("未登入的身份清掉舊讀數")
	}
	f.h.screen = quotaagy.PaneBegin + "\nAuthentication required\n"
	f.d.RefreshIdentities(context.Background(), "m4p")
	if strings.Join(f.idLogins, ",") != "ag1" || f.d.Backoff.Active("m4p#agy:ag1", ports.HostFence{HostID: "m4p", Generation: 1}) {
		t.Fatal("明確未登入只翻旗標、不進冷卻", f.idLogins)
	}
	f.h.screen = quotaagy.PaneBegin + "\n"
	f.d.RefreshIdentities(context.Background(), "m4p")
	if !f.d.Backoff.Active("m4p#agy:ag1", ports.HostFence{HostID: "m4p", Generation: 1}) {
		t.Fatal("其他失敗冷卻 15 分鐘")
	}
	n := len(f.h.creates)
	f.d.OnIdentityLoggedIn(context.Background(), "m4p", "ag1")
	if len(f.h.creates) != n+1 {
		t.Fatal("剛登入：清冷卻並立刻探")
	}
}

func TestALocalAgyHostUsesTheShellScriptNotAPane(t *testing.T) {
	yes := true
	f := newAgyFixture(t, &yes)
	f.exec.res = ports.ExecResult{Stdout: agyUsageJSON}
	if ok, err := f.d.RefreshAgy(context.Background(), "local"); !ok || err != nil || len(f.h.creates) != 0 || len(f.exec.cmds) != 1 {
		t.Fatal(ok, err, f.h.creates, f.exec.cmds)
	}
	if !strings.Contains(f.exec.cmds[0], "usage --output-format json") || strings.Contains(f.exec.cmds[0], quotaagy.PaneBegin) {
		t.Fatal("the default account runs the plain probe script", f.exec.cmds[0])
	}
	if _, has := f.store.Get("agy"); !has {
		t.Fatal("the local reading lands on the bare key")
	}
	delete(f.tools["local"].Tools, "agy")
	if ok, err := f.d.RefreshAgy(context.Background(), "local"); ok || err != nil {
		t.Fatal("沒裝 agy：Ok(false)，不報錯", ok, err)
	}
}
