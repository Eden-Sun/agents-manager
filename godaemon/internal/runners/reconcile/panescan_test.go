package reconcile

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type scanHerdr struct {
	*shellHerdr
	mu       sync.Mutex
	snapshot json.RawMessage
	snapErr  error
}

func (h *scanHerdr) SessionSnapshot(context.Context, ports.HostFence, ports.SessionID) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.snapshot, h.snapErr
}

type scanHosts struct {
	mu      sync.Mutex
	names   []string
	down    map[string]bool
	unknown bool
}

func (h *scanHosts) SessionForHost(context.Context, string) (string, bool) { return "test", !h.unknown }
func (h *scanHosts) Names(context.Context) []string                        { return h.names }
func (h *scanHosts) Connected(_ context.Context, host string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.down[host]
}

type coverFunc func(map[string]any) bool

func (f coverFunc) CoversPane(p map[string]any) bool { return f(p) }

type scanEnv struct {
	*paneEnv
	s         *PaneScan
	herdr     *scanHerdr
	hosts     *scanHosts
	clock     *portstest.FakeClock
	probeWS   map[string]bool
	footprint PaneCover
	footErr   error
	owned     PaneCover
	shared    bool
	settings  PaneSettings
}

func newScanEnv(t *testing.T) *scanEnv {
	t.Helper()
	pe := newPaneEnv(t)
	pe.exec("DELETE FROM projects")
	se := &scanEnv{paneEnv: pe, herdr: &scanHerdr{shellHerdr: pe.herdr}, hosts: &scanHosts{names: []string{"local"}, down: map[string]bool{}},
		clock: portstest.NewFakeClock(time.Now().UnixMilli()), probeWS: map[string]bool{},
		settings: PaneSettings{IdleCloseSecs: 21600, ScratchName: "scratch", CloseLogLines: 20}}
	s, err := NewPaneScan(ScanDeps{
		Panes: pe.p, Herdr: se.herdr, Hosts: se.hosts,
		Footprint: func(context.Context, string, string) (PaneCover, error) { return se.footprint, se.footErr },
		Owned:     func(context.Context, string) (PaneCover, bool, error) { return se.owned, se.shared, nil },
		IsOurs:    func(_ context.Context, _, _ string, ws string) bool { return se.probeWS[ws] },
		Inbox:     StoreInbox{Store: pe.store},
		Settings:  func(context.Context) PaneSettings { return se.settings },
		Clock:     se.clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	se.s = s
	return se
}

func (se *scanEnv) projectAndBot() {
	now := db.Now()
	se.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES ('p1','/tmp/p1','p1','local',?)", now)
	se.addBot("b1")
}

func (se *scanEnv) addBot(id string) {
	se.n++
	se.exec("INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, created_at, position) VALUES (?,'p1',?,'claude','[]',0,1,'t',?,?)",
		id, id, db.Now(), se.n)
}

func (se *scanEnv) fetchBot(id string) db.Bot {
	se.t.Helper()
	var bot *db.Bot
	if err := se.store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](context.Background(), q, id)
		return err
	}); err != nil || bot == nil {
		se.t.Fatalf("bot %s: %v", id, err)
	}
	return *bot
}

func (se *scanEnv) cols(stmt string, args ...any) string {
	se.t.Helper()
	var out string
	if err := se.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		names, err := rows.Columns()
		if err != nil {
			return err
		}
		if !rows.Next() {
			return sql.ErrNoRows
		}
		vals := make([]any, len(names))
		ptrs := make([]any, len(names))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		out = fmt.Sprint(vals)
		return rows.Err()
	}); err != nil {
		se.t.Fatalf("%s: %v", stmt, err)
	}
	return out
}

func (se *scanEnv) record(panes []map[string]any, observed map[string]*paneObserved) ScanOutcome {
	se.t.Helper()
	time.Sleep(2 * time.Millisecond)
	out, _, err := se.s.RecordScan(context.Background(), "local", panes, observed, db.Now())
	if err != nil {
		se.t.Fatal(err)
	}
	return out
}

func (se *scanEnv) notify() int {
	se.t.Helper()
	n, err := se.s.NotifyCount(context.Background(), "local")
	if err != nil {
		se.t.Fatal(err)
	}
	return n
}

func (se *scanEnv) adopt(pane, bot string) {
	se.t.Helper()
	if _, err := se.p.Adopt(context.Background(), pane, "local", AdoptIn{OwnerBotID: &bot}); err != nil {
		se.t.Fatal(err)
	}
}

func isoIn(d time.Duration) string {
	return time.Now().Add(d).UTC().Format("2006-01-02T15:04:05.000Z")
}

func pn(id string, agent any, rev int) map[string]any {
	return map[string]any{"pane_id": id, "workspace_id": "w1", "tab_id": "t1", "cwd": "/tmp", "agent": agent, "revision": json.Number(strconv.Itoa(rev))}
}

func pnAt(id, tab, cwd string) map[string]any {
	return map[string]any{"pane_id": id, "workspace_id": "w1", "tab_id": tab, "cwd": cwd, "revision": json.Number("1")}
}

func labeled(id, label string) map[string]any {
	p := pn(id, nil, 1)
	p["label"] = label
	return p
}

func obs(foreground, bot, project string, listen ...uint16) *paneObserved {
	f := memproc.PaneFacts{PIDs: []int32{1}, ListenPIDs: []int32{1}, ShellOnly: foreground == "", EnvSeen: bot != "" || project != ""}
	if foreground != "" {
		f.Foreground = &foreground
	}
	if bot != "" {
		f.BotIDs = []string{bot}
	}
	if project != "" {
		f.ProjectIDs = []string{project}
	}
	return &paneObserved{Facts: f, Ports: listen}
}

func idleObs() *paneObserved {
	return &paneObserved{Facts: memproc.PaneFacts{PIDs: []int32{1}, ShellOnly: true}}
}

func TestTheScanKeepsAgentPanesOutAndTracksOutputByRevision(t *testing.T) {
	se := newScanEnv(t)
	se.probe.dumpErr = errors.New("no ps here")
	ctx := context.Background()
	panes := []map[string]any{pn("w1:pA", "claude", 3), pn("w1:pB", nil, 7)}
	scan, err := se.s.scanHost(ctx, "local", panes)
	if err != nil {
		t.Fatal(err)
	}
	if scan.Panes != 1 || scan.Complete {
		t.Fatalf("only the non-agent pane, and a factless round is incomplete: %+v", scan)
	}
	if got := se.cols("SELECT owned_by, kind, last_revision FROM panes WHERE pane_id='w1:pB'"); got != "[none service 7]" {
		t.Fatal(got)
	}
	outAt := se.scalar("SELECT last_output_at FROM panes WHERE pane_id='w1:pB'").(string)
	if first := se.scalar("SELECT first_seen FROM panes WHERE pane_id='w1:pB'").(string); first != outAt {
		t.Fatal("first sight uses first_seen as the output baseline")
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := se.s.scanHost(ctx, "local", panes); err != nil {
		t.Fatal(err)
	}
	if same := se.scalar("SELECT last_output_at FROM panes WHERE pane_id='w1:pB'").(string); same != outAt {
		t.Fatal("an unchanged revision is not output")
	}
	if _, err := se.s.scanHost(ctx, "local", []map[string]any{pn("w1:pA", "claude", 3), pn("w1:pB", nil, 8)}); err != nil {
		t.Fatal(err)
	}
	if newer := se.scalar("SELECT last_output_at FROM panes WHERE pane_id='w1:pB'").(string); newer <= outAt {
		t.Fatalf("%s > %s", newer, outAt)
	}
	se.exec("UPDATE panes SET last_seen=? WHERE host='local' AND pane_id='w1:pB'", isoIn(-60*time.Second))
	scan, err = se.s.scanHost(ctx, "local", []map[string]any{pn("w1:pA", "claude", 3)})
	if err != nil || scan.Panes != 0 || !scan.Complete {
		t.Fatal(scan, err)
	}
	if n := se.count("SELECT COUNT(*) FROM panes"); n != 0 {
		t.Fatalf("a non-agent pane missing from the snapshot is removed, %d left", n)
	}
}

func TestARoundWithoutFactsKeepsTheLastKnownKindAndOwner(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	const row = "SELECT kind, owned_by, project_id, owner_bot_id, foreground, listen_ports FROM panes WHERE pane_id=?"
	dev := map[string]any{"pane_id": "w1:pDev", "workspace_id": "w1", "tab_id": "t1", "cwd": "/elsewhere", "revision": json.Number("1")}
	if scan := se.record([]map[string]any{dev}, map[string]*paneObserved{"w1:pDev": obs("next dev", "b1", "p1", 3010)}); !scan.Complete {
		t.Fatal(scan)
	}
	before := se.cols(row, "w1:pDev")
	if before != "[service bot p1 b1 next dev 3010]" {
		t.Fatal(before)
	}
	moved := map[string]any{"pane_id": "w1:pDev", "workspace_id": "w2", "tab_id": "t9", "cwd": "/elsewhere", "revision": json.Number("2")}
	fresh := pnAt("w1:pNew", "t1", "/elsewhere")
	scan := se.record([]map[string]any{moved, fresh}, map[string]*paneObserved{"w1:pDev": nil})
	if scan.Panes != 2 || scan.Complete || scan.RenameScratch != nil {
		t.Fatalf("%+v", scan)
	}
	if after := se.cols(row, "w1:pDev"); after != before {
		t.Fatalf("kind, owner, foreground and ports carry over: %s", after)
	}
	if ws := se.scalar("SELECT workspace_id FROM panes WHERE pane_id='w1:pDev'"); ws != "w2" {
		t.Fatal("the position still updates", ws)
	}
	if got := se.cols("SELECT kind, owned_by FROM panes WHERE pane_id='w1:pNew'"); got != "[service none]" {
		t.Fatal("a first-seen factless pane is a service, never an idle shell:", got)
	}
}

func TestABotLookupErrorKeepsExistingOwnershipAndDefersFirstSeenPanes(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	const row = "SELECT kind, owned_by, project_id, owner_bot_id, bound_project_id, orphaned, scratch FROM panes WHERE host='local' AND pane_id=?"
	existing := pnAt("w1:pExisting", "t1", "/elsewhere")
	if first := se.record([]map[string]any{existing}, map[string]*paneObserved{"w1:pExisting": obs("", "b1", "")}); !first.Complete {
		t.Fatal(first)
	}
	before := se.cols(row, "w1:pExisting")
	if before != "[shell bot p1 b1 p1 0 0]" {
		t.Fatal(before)
	}
	snapshot := []map[string]any{existing, pnAt("w1:pNew", "t2", "/elsewhere")}
	facts := map[string]*paneObserved{"w1:pExisting": obs("", "b1", ""), "w1:pNew": obs("next dev", "b1", "", 3010)}
	se.hide("bots")
	scan, _, err := se.s.RecordScan(context.Background(), "local", snapshot, facts, db.Now())
	se.unhide("bots")
	if err != nil {
		t.Fatal(err)
	}
	if scan.Complete || scan.RenameScratch != nil {
		t.Fatalf("an unreadable bot lookup leaves the scan incomplete and picks no scratch: %+v", scan)
	}
	if after := se.cols(row, "w1:pExisting"); after != before {
		t.Fatal("a known pane keeps its last classification and owner:", after)
	}
	if got := se.cols(row, "w1:pNew"); got != "[service bot <nil> b1 <nil> 0 0]" {
		t.Fatal(got)
	}
	if recovered := se.record(snapshot, facts); !recovered.Complete {
		t.Fatal("the next scan retries the lookup")
	}
	const short = "SELECT kind, owned_by, project_id, bound_project_id FROM panes WHERE host='local' AND pane_id=?"
	if got := se.cols(short, "w1:pExisting"); got != "[shell bot p1 p1]" {
		t.Fatal(got)
	}
	if got := se.cols(short, "w1:pNew"); got != "[service bot p1 p1]" {
		t.Fatal(got)
	}
}

func TestAnAdoptedOwnerLookupErrorDefersThatPane(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	pane := pnAt("w1:pU", "t1", "/Users/me")
	se.record([]map[string]any{pane}, map[string]*paneObserved{"w1:pU": obs("", "", "")})
	se.adopt("w1:pU", "b1")
	before := se.cols("SELECT owner_bot_id, project_id, owner_adopted FROM panes WHERE pane_id='w1:pU'")
	se.hide("bots")
	scan, _, err := se.s.RecordScan(context.Background(), "local", []map[string]any{pane}, map[string]*paneObserved{"w1:pU": obs("", "", "")}, db.Now())
	se.unhide("bots")
	if err != nil || scan.Complete {
		t.Fatal(scan, err)
	}
	if after := se.cols("SELECT owner_bot_id, project_id, owner_adopted FROM panes WHERE pane_id='w1:pU'"); after != before {
		t.Fatal(after)
	}
}

func scratchCand(id, kind, ownedBy, firstSeen string) ScratchCandidate {
	return ScratchCandidate{PaneID: id, Kind: kind, OwnedBy: ownedBy, FirstSeen: firstSeen}
}

func TestTheScratchIsPickedByPaneIDAndItSticks(t *testing.T) {
	t.Parallel()
	pick := func(reserved string, cands ...ScratchCandidate) string {
		if c := PickScratch(cands, reserved, reserved != ""); c != nil {
			return c.PaneID
		}
		return ""
	}
	tail := scratchCand("w1:pTail", "service", "none", "2026-09-16T00:00:00Z")
	zsh := scratchCand("w1:pZsh", "shell", "none", "2026-09-16T01:00:00Z")
	if got := pick("", tail, zsh); got != "w1:pZsh" {
		t.Fatal("a service cannot take the scratch slot:", got)
	}
	early := scratchCand("w1:pEarly", "shell", "none", "2026-09-15T00:00:00Z")
	name := "scratch"
	squatter := zsh
	squatter.Label = &name
	if got := pick("", early, squatter); got != "w1:pEarly" {
		t.Fatal("a name collision cannot take it:", got)
	}
	busy := zsh
	busy.Kind, busy.Scratch = "service", true
	if got := pick("", early, busy); got != "w1:pZsh" {
		t.Fatal("the flag sticks through a rename:", got)
	}
	orphan := early
	orphan.Orphaned = true
	if got := pick("", orphan, scratchCand("w1:pUser", "shell", "user", "2026-09-14T00:00:00Z"), zsh); got != "w1:pZsh" {
		t.Fatal(got)
	}
	if got := pick("w1:pGone", early, zsh); got != "" {
		t.Fatal("a reserved scratch that is not a candidate promotes nobody:", got)
	}
	back := zsh
	back.FirstSeen = "2026-09-17T00:00:00Z"
	if got := pick("w1:pZsh", early, back); got != "w1:pZsh" {
		t.Fatal(got)
	}
	tie := scratchCand("w1:pA", "shell", "none", early.FirstSeen)
	if got := pick("", early, tie); got != "w1:pA" {
		t.Fatal("equal first_seen breaks by pane id:", got)
	}
}

func TestAScratchRunningAnAgentIsKeptByPaneIDEvenWhenNamesCollide(t *testing.T) {
	se := newScanEnv(t)
	flagged := func() string {
		return strings.Join(se.strings("SELECT pane_id FROM panes WHERE host='local' AND scratch=1"), ",")
	}
	both := map[string]*paneObserved{"w1:pA": idleObs(), "w1:pOther": idleObs()}
	only := map[string]*paneObserved{"w1:pOther": idleObs()}
	if first := se.record([]map[string]any{labeled("w1:pA", "scratch"), labeled("w1:pOther", "scratch")}, both); first.RenameScratch != nil {
		t.Fatal("already named scratch")
	}
	if flagged() != "w1:pA" {
		t.Fatal(flagged())
	}
	agent := pn("w1:pA", "claude", 2)
	agent["label"] = "renamed"
	second := se.record([]map[string]any{agent, labeled("w1:pOther", "scratch")}, only)
	if !second.Complete || second.RenameScratch != nil || flagged() != "" {
		t.Fatalf("the scratch is alive as an agent pane, nobody is promoted: %+v %q", second, flagged())
	}
	third := se.record([]map[string]any{labeled("w1:pA", "renamed"), labeled("w1:pOther", "scratch")}, both)
	if third.RenameScratch == nil || *third.RenameScratch != "w1:pA" {
		t.Fatalf("it comes back as the scratch and gets its name back: %+v", third)
	}
	if fourth := se.record([]map[string]any{pn("w1:pA", "claude", 3), labeled("w1:pOther", "scratch")}, only); fourth.RenameScratch != nil {
		t.Fatal(fourth)
	}
	fifth := se.record([]map[string]any{labeled("w1:pOther", "x")}, only)
	if fifth.RenameScratch == nil || *fifth.RenameScratch != "w1:pOther" {
		t.Fatalf("once the old scratch is gone the next one is promoted: %+v", fifth)
	}
}

func TestADeletedProjectsPaneIsAnOrphanNotTheScratch(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	build := pnAt("w1:pBuild", "t1", "/tmp/p1")
	if scan := se.record([]map[string]any{build}, map[string]*paneObserved{"w1:pBuild": obs("", "b1", "p1")}); scan.RenameScratch != nil {
		t.Fatal("an owned pane is not the scratch")
	}
	se.exec("UPDATE projects SET deleted_at=? WHERE id='p1'", db.Now())
	time.Sleep(5 * time.Millisecond)
	scan := se.record([]map[string]any{build, pnAt("w1:pMine", "t2", "/Users/me")}, map[string]*paneObserved{"w1:pBuild": idleObs(), "w1:pMine": idleObs()})
	if !scan.Complete || scan.RenameScratch == nil || *scan.RenameScratch != "w1:pMine" {
		t.Fatalf("%+v", scan)
	}
	if got := se.cols("SELECT owned_by, orphaned, scratch FROM panes WHERE pane_id='w1:pBuild'"); got != "[none 1 0]" {
		t.Fatal(got)
	}
	if n := se.notify(); n != 1 {
		t.Fatal(n)
	}
	if kinds := strings.Join(se.strings("SELECT kind FROM supervisor_inbox"), ","); kinds != "pane_orphaned" {
		t.Fatal(kinds)
	}
	if n := se.notify(); n != 0 {
		t.Fatal("the same pane is only reported once")
	}
}

func TestFreshUnownedPanesWaitSixtySecondsBeforeNotification(t *testing.T) {
	se := newScanEnv(t)
	for id, firstSeen := range map[string]string{"w1:pFresh": isoIn(0), "w1:pAged": isoIn(-61 * time.Second)} {
		se.exec("INSERT INTO panes (pane_id, host, kind, owned_by, scratch, orphaned, last_output_at, first_seen, last_seen) VALUES (?,'local','shell','none',0,0,?,?,?)",
			id, firstSeen, firstSeen, firstSeen)
	}
	if n := se.notify(); n != 1 {
		t.Fatal("only a pane past the grace period is notified:", n)
	}
	if got := strings.Join(se.strings("SELECT pane_id FROM panes WHERE unowned_notified_at IS NOT NULL ORDER BY pane_id"), ","); got != "w1:pAged" {
		t.Fatal(got)
	}
	if n := se.notify(); n != 0 {
		t.Fatal(n)
	}
	payload := se.scalar("SELECT payload_json FROM supervisor_inbox WHERE kind='pane_unowned'").(string)
	var body map[string]any
	if err := json.Unmarshal([]byte(payload), &body); err != nil {
		t.Fatal(err)
	}
	if body["host"] != "local" || body["pane_id"] != "w1:pAged" || body["kind"] != "shell" || body["message"] != msgPaneUnowned || body["owner_bot_id"] != nil {
		t.Fatal(body)
	}
	key := se.scalar("SELECT event_key FROM supervisor_inbox WHERE kind='pane_unowned'").(string)
	if !strings.HasPrefix(key, "pane_unowned:local:w1:pAged:") {
		t.Fatal("the key carries first_seen so a reused pane id notifies again:", key)
	}
}

func TestAdoptingAFreshUnownedPanePreventsItsDelayedNotification(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	fresh := db.Now()
	se.exec("INSERT INTO panes (pane_id, host, kind, owned_by, scratch, orphaned, last_output_at, first_seen, last_seen) VALUES ('w1:pU','local','shell','none',0,0,?,?,?)", fresh, fresh, fresh)
	if n := se.notify(); n != 0 {
		t.Fatal("a newly seen pane stays inside the adoption window")
	}
	se.adopt("w1:pU", "b1")
	se.record([]map[string]any{pnAt("w1:pU", "t1", "/Users/me")}, map[string]*paneObserved{"w1:pU": obs("", "", "")})
	se.exec("UPDATE panes SET first_seen=? WHERE host='local' AND pane_id='w1:pU'", isoIn(-61*time.Second))
	if n := se.notify(); n != 0 {
		t.Fatal(n)
	}
	if got := se.cols("SELECT owned_by, unowned_notified_at FROM panes WHERE host='local' AND pane_id='w1:pU'"); got != "[bot <nil>]" {
		t.Fatal(got)
	}
	if n := se.count("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='pane_unowned'"); n != 0 {
		t.Fatal(n)
	}
}

func TestAPaneWithoutABotMarkerFallsBackToItsCwd(t *testing.T) {
	t.Parallel()
	projects := [][2]string{{"p-outer", "/Users/me/project"}, {"p-am", "/Users/me/project/agents-manager"}}
	for cwd, want := range map[string]string{
		"/Users/me/project/agents-manager":         "p-am",
		"/Users/me/project/agents-manager/web/src": "p-am",
		"/Users/me/project/other":                  "p-outer",
		"/Users/me/project/":                       "p-outer",
		"/tmp":                                     "",
		"":                                         "",
		"/Users/me/projectX":                       "",
	} {
		got, ok := ProjectForCwd(cwd, projects)
		if got != want || ok != (want != "") {
			t.Errorf("%q → %q %v, want %q", cwd, got, ok, want)
		}
	}
	if _, ok := ProjectForCwd("/x", [][2]string{{"p", ""}}); ok {
		t.Error("an empty project path matches nothing")
	}
}

func TestOnlyTheScratchIsSparedAndTheRestAreReportedOnce(t *testing.T) {
	se := newScanEnv(t)
	se.probe.dumpErr = errors.New("no ps here")
	old := isoIn(-9 * time.Hour)
	for _, r := range []struct {
		id, firstSeen string
		scratch       int
	}{{"w1:pScratch", "2026-09-16T00:00:00.000Z", 1}, {"w1:pExtra", "2026-09-16T01:00:00.000Z", 0}} {
		se.exec("INSERT INTO panes (pane_id, host, kind, owned_by, scratch, last_output_at, first_seen, last_seen) VALUES (?,'local','shell','none',?,?,?,?)",
			r.id, r.scratch, old, r.firstSeen, old)
	}
	if n := se.notify(); n != 1 {
		t.Fatal("only the extra one is reported:", n)
	}
	if got := strings.Join(se.strings("SELECT pane_id FROM panes WHERE unowned_notified_at IS NOT NULL ORDER BY pane_id"), ","); got != "w1:pExtra" {
		t.Fatal(got)
	}
	if n := se.notify(); n != 0 {
		t.Fatal(n)
	}
	closed, err := se.s.GCPanes(context.Background(), "local")
	if err != nil || closed != 0 {
		t.Fatal(closed, err)
	}
	if n := se.count("SELECT COUNT(*) FROM panes"); n != 2 {
		t.Fatal("a pane that cannot be verified stays as it is:", n)
	}
	for _, c := range se.herdr.CallsSnapshot() {
		if c.Method == "pane.close" {
			t.Fatal("nothing may be closed without facts")
		}
	}
}

func TestAUserPaneIsOnlyAGCCandidateAfterSomeoneSignsForIt(t *testing.T) {
	se := newScanEnv(t)
	se.probe.dumpErr = errors.New("no ps here")
	fresh, old := db.Now(), isoIn(-9*time.Hour)
	for _, r := range []struct {
		id, outAt, owned string
		optin            int
	}{{"w1:pUser", old, "user", 0}, {"w1:pSigned", old, "user", 1}, {"w1:pFresh", fresh, "bot", 0}} {
		se.exec("INSERT INTO panes (pane_id, host, kind, owned_by, gc_optin, last_output_at, first_seen, last_seen) VALUES (?,'local','shell',?,?,?,?,?)",
			r.id, r.owned, r.optin, r.outAt, old, fresh)
	}
	closed, err := se.s.GCPanes(context.Background(), "local")
	if err != nil || closed != 0 || se.count("SELECT COUNT(*) FROM panes") != 3 {
		t.Fatal(closed, err)
	}
}

func TestAReportedPurposeIsKeptWithoutOverwritingTheScannedOwner(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	se.addBot("b2")
	b1, b2 := se.fetchBot("b1"), se.fetchBot("b2")
	ctx := context.Background()
	const row = "SELECT owner_bot_id, purpose FROM panes WHERE pane_id='w1:pS'"
	for _, step := range []struct {
		bot     db.Bot
		purpose string
		want    string
	}{{b1, "dev-server", "[b1 dev-server]"}, {b2, "logs", "[b1 logs]"}, {b1, "", "[b1 logs]"}} {
		if err := se.s.NotePurpose(ctx, "local", "w1:pS", step.bot, step.purpose); err != nil {
			t.Fatal(err)
		}
		if got := se.cols(row); got != step.want {
			t.Fatalf("%s, want %s", got, step.want)
		}
	}
	if err := se.s.NotePurpose(ctx, "local", "  ", b1, "x"); err != nil || se.count("SELECT COUNT(*) FROM panes") != 1 {
		t.Fatal("a blank pane id records nothing")
	}
	if got := se.cols("SELECT kind, project_id, bound_project_id FROM panes WHERE pane_id='w1:pS'"); got != "[shell p1 p1]" {
		t.Fatal(got)
	}
	if len(se.side.announced) != 3 {
		t.Fatal("every recorded report announces the table:", se.side.announced)
	}
}

func TestAnotherBotsReportCannotTurnAUsersPaneIntoAGCCandidate(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	se.addBot("b2")
	pane := pnAt("w1:pU", "t1", "/tmp/p1/src")
	idle := map[string]*paneObserved{"w1:pU": idleObs()}
	se.record([]map[string]any{pane}, idle)
	if got := se.scalar("SELECT owned_by FROM panes WHERE pane_id='w1:pU'"); got != "user" {
		t.Fatal(got)
	}
	if err := se.s.NotePurpose(context.Background(), "local", "w1:pU", se.fetchBot("b2"), "x"); err != nil {
		t.Fatal(err)
	}
	se.record([]map[string]any{pane}, idle)
	if got := se.cols("SELECT owner_bot_id, owned_by FROM panes WHERE pane_id='w1:pU'"); got != "[<nil> user]" {
		t.Fatal("another bot's report cannot change ownership:", got)
	}
	old, user := "2026-09-01T01:00:00.000Z", "user"
	if why := se.s.gcSkip("shell", false, &user, 0, old, old, 21600); why != gcUserPane {
		t.Fatal(why)
	}
}

func TestAReportForAnOldUnownedPaneOnlyRecordsThePurpose(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	old := "2026-09-01T01:00:00.000Z"
	se.exec("INSERT INTO panes (pane_id, host, kind, last_output_at, first_seen, last_seen) VALUES ('w1:pO','local','shell',?,?,?)", old, old, old)
	if err := se.s.NotePurpose(context.Background(), "local", "w1:pO", se.fetchBot("b1"), "hi"); err != nil {
		t.Fatal(err)
	}
	if got := se.cols("SELECT owner_bot_id, purpose, owned_by FROM panes WHERE pane_id='w1:pO'"); got != "[<nil> hi none]" {
		t.Fatal(got)
	}
}

func TestTheClaimWindowIsSixtySecondsAndOnlyForTheReporter(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	se.addBot("b2")
	b1 := se.fetchBot("b1")
	ctx := context.Background()
	for _, r := range []struct {
		id, firstSeen string
		owner         any
		adopted       int
		want          string
	}{
		{"w1:in", isoIn(-50 * time.Second), nil, 0, "b1"},
		{"w1:out", isoIn(-70 * time.Second), nil, 0, "<nil>"},
		{"w1:mine", isoIn(-10 * time.Second), "b1", 0, "b1"},
		{"w1:theirs", isoIn(-10 * time.Second), "b2", 0, "b2"},
		{"w1:adopted", isoIn(-10 * time.Second), nil, 1, "<nil>"},
		{"w1:garbled", "not-a-time", nil, 0, "<nil>"},
	} {
		se.exec("INSERT INTO panes (pane_id, host, kind, owner_bot_id, owner_adopted, last_output_at, first_seen, last_seen) VALUES (?,'local','shell',?,?,?,?,?)",
			r.id, r.owner, r.adopted, r.firstSeen, r.firstSeen, r.firstSeen)
		if err := se.s.NotePurpose(ctx, "local", r.id, b1, "p"); err != nil {
			t.Fatal(err)
		}
		if got := se.cols("SELECT owner_bot_id FROM panes WHERE pane_id=?", r.id); got != "["+r.want+"]" {
			t.Errorf("%s: owner %s, want %s", r.id, got, r.want)
		}
		if got := se.scalar("SELECT purpose FROM panes WHERE pane_id=?", r.id); got != "p" {
			t.Errorf("%s: the purpose is always recorded", r.id)
		}
	}
}

func TestTheScannedOwnerWinsOverAnEarlyReportButNotOverAnAdopt(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	se.addBot("b2")
	const owner = "SELECT owner_bot_id, owned_by, project_id FROM panes WHERE pane_id='w1:pS'"
	pane := []map[string]any{pnAt("w1:pS", "t1", "/Users/me")}
	if err := se.s.NotePurpose(context.Background(), "local", "w1:pS", se.fetchBot("b2"), "build"); err != nil {
		t.Fatal(err)
	}
	se.record(pane, map[string]*paneObserved{"w1:pS": idleObs()})
	if got := se.cols(owner); got != "[b2 bot p1]" {
		t.Fatal("a round that cannot read the env still counts the reported binding:", got)
	}
	env := map[string]*paneObserved{"w1:pS": obs("", "b1", "p1")}
	se.record(pane, env)
	if got := se.cols(owner); got != "[b1 bot p1]" {
		t.Fatal("the scanned AM_BOT_ID wins over the early report:", got)
	}
	se.adopt("w1:pS", "b2")
	se.record(pane, env)
	if got := se.cols(owner); got != "[b2 bot p1]" {
		t.Fatal("an adopted owner is not overwritten by the scan:", got)
	}
}

func TestAnAdoptedUnownedPaneStaysInItsOwnersProjectAfterTheNextScan(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	const state = "SELECT owner_bot_id, owned_by, project_id, orphaned FROM panes WHERE pane_id='w1:pU'"
	pane := []map[string]any{pnAt("w1:pU", "t1", "/Users/me")}
	none := map[string]*paneObserved{"w1:pU": obs("", "", "")}
	se.record(pane, none)
	if got := se.cols(state); got != "[<nil> none <nil> 0]" {
		t.Fatal(got)
	}
	se.adopt("w1:pU", "b1")
	if got := se.scalar("SELECT project_id FROM panes WHERE pane_id='w1:pU'"); got != "p1" {
		t.Fatal(got)
	}
	se.record(pane, none)
	if got := se.cols(state); got != "[b1 bot p1 0]" {
		t.Fatal("the next scan cannot undo the adopt:", got)
	}
	se.record(pane, map[string]*paneObserved{"w1:pU": idleObs()})
	if got := se.cols(state); got != "[b1 bot p1 0]" {
		t.Fatal(got)
	}
}

func TestAdoptingAnOrphanToALiveBotClearsTheOrphanFlagForGood(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	pane := []map[string]any{pnAt("w1:pU", "t1", "/Users/me")}
	orphan := map[string]*paneObserved{"w1:pU": obs("", "gone-bot", "p1")}
	se.record(pane, orphan)
	if got := se.scalar("SELECT orphaned FROM panes WHERE pane_id='w1:pU'"); got != int64(1) {
		t.Fatal("the env names a deleted bot:", got)
	}
	se.adopt("w1:pU", "b1")
	se.record(pane, orphan)
	if got := se.cols("SELECT owner_bot_id, owned_by, project_id, orphaned FROM panes WHERE pane_id='w1:pU'"); got != "[b1 bot p1 0]" {
		t.Fatal(got)
	}
}

func TestAdoptingAUserPaneDoesNotTurnItIntoABotPane(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	pane := []map[string]any{pnAt("w1:pU", "t1", "/tmp/p1")}
	none := map[string]*paneObserved{"w1:pU": obs("", "", "")}
	se.record(pane, none)
	if got := se.scalar("SELECT owned_by FROM panes WHERE pane_id='w1:pU'"); got != "user" {
		t.Fatal(got)
	}
	se.adopt("w1:pU", "b1")
	se.record(pane, none)
	if got := se.cols("SELECT owned_by, gc_optin FROM panes WHERE pane_id='w1:pU'"); got != "[user 0]" {
		t.Fatal(got)
	}
}

func TestAPaneReportedAfterAStaleScansSnapshotWasTakenSurvivesItsCleanup(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	scannedAt := isoIn(-time.Second)
	if err := se.s.NotePurpose(context.Background(), "local", "w1:pFresh", se.fetchBot("b1"), "剛開的 build pane"); err != nil {
		t.Fatal(err)
	}
	scan, _, err := se.s.RecordScan(context.Background(), "local", []map[string]any{pn("w1:pOld", nil, 1)}, map[string]*paneObserved{"w1:pOld": obs("", "", "")}, scannedAt)
	if err != nil || !scan.Complete {
		t.Fatal(scan, err)
	}
	if got := se.scalar("SELECT purpose FROM panes WHERE pane_id='w1:pFresh'"); got != "剛開的 build pane" {
		t.Fatal("a pane reported after the snapshot was taken is not this snapshot's to remove:", got)
	}
	scan, gone, err := se.s.RecordScan(context.Background(), "local", nil, nil, scannedAt)
	if err != nil || !scan.Complete || len(gone) != 0 || se.count("SELECT COUNT(*) FROM panes WHERE pane_id='w1:pFresh'") != 1 {
		t.Fatal("the empty-snapshot cleanup honours the same cutoff:", gone, err)
	}
}

func (se *scanEnv) shellRow(id string) {
	stamp := isoIn(-60 * time.Second)
	se.exec("INSERT INTO panes (pane_id, host, workspace_id, tab_id, kind, last_output_at, first_seen, last_seen) VALUES (?, 'local', 'w1', 't1', 'shell', ?, ?, ?)", id, stamp, stamp, stamp)
}

func TestAPaneThatVanishedFromTheScanLosesItsShellDraft(t *testing.T) {
	se := newScanEnv(t)
	se.probe.dumpErr = errors.New("no ps here")
	se.shellRow("w1:p9")
	se.shellRow("w1:p8")
	if _, err := se.s.scanHost(context.Background(), "local", []map[string]any{pn("w1:p8", nil, 1)}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(se.side.drafts, ","); got != "local/w1:p9" {
		t.Fatal("only the vanished pane loses its draft:", got)
	}
	if len(se.side.announced) != 1 {
		t.Fatal("each scan announces the table once")
	}
	se.exec("UPDATE panes SET last_seen=? WHERE pane_id='w1:p8'", isoIn(-60*time.Second))
	if _, err := se.s.scanHost(context.Background(), "local", nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(se.side.drafts, ","); got != "local/w1:p9,local/w1:p8" {
		t.Fatal(got)
	}
}

func TestRecordScanReportsExactlyThePanesItRemoved(t *testing.T) {
	se := newScanEnv(t)
	se.shellRow("w1:p9")
	ctx := context.Background()
	_, gone, err := se.s.RecordScan(ctx, "local", []map[string]any{pn("w1:p9", nil, 1)}, nil, db.Now())
	if err != nil || len(gone) != 0 {
		t.Fatal(gone, err)
	}
	se.exec("UPDATE panes SET last_seen=? WHERE pane_id='w1:p9'", isoIn(-60*time.Second))
	_, gone, err = se.s.RecordScan(ctx, "local", []map[string]any{pn("w1:pOther", nil, 1), pn("w1:it's", nil, 1)}, nil, db.Now())
	if err != nil || strings.Join(gone, ",") != "w1:p9" {
		t.Fatal(gone, err)
	}
	if n := se.count("SELECT COUNT(*) FROM panes WHERE pane_id=?", "w1:it's"); n != 1 {
		t.Fatal("a quote in a pane id is escaped in the keep list")
	}
}

func snapshotOf(panes ...map[string]any) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"panes": panes, "workspaces": []any{}})
	return raw
}

func TestThePeriodicRescanKeepsTheTableInStepWithHerdr(t *testing.T) {
	se := newScanEnv(t)
	se.probe.dumpErr = errors.New("no ps here")
	ctx := context.Background()
	se.herdr.snapshot = snapshotOf(map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "tab_id": "t1", "cwd": "/tmp", "revision": 1})
	scan, err := se.s.Rescan(ctx, "local")
	if err != nil || scan.Panes != 1 || se.rows("w1:p1") != 1 {
		t.Fatal(scan, err)
	}
	if got := se.scalar("SELECT last_revision FROM panes WHERE pane_id='w1:p1'"); got != int64(1) {
		t.Fatal("the revision is read from the raw snapshot:", got)
	}
	se.herdr.snapshot = snapshotOf(map[string]any{"pane_id": "w1:p1", "workspace_id": "w1", "tab_id": "t1", "cwd": "/tmp", "agent": "claude", "revision": 2})
	if scan, err = se.s.Rescan(ctx, "local"); err != nil || scan.Panes != 0 {
		t.Fatal("an agent pane is not this table's:", scan, err)
	}
	se.herdr.snapshot = json.RawMessage(`{"workspaces":[]}`)
	if _, err = se.s.Rescan(ctx, "local"); err == nil || !strings.Contains(err.Error(), "has no `panes`") {
		t.Fatal("a snapshot without panes is skipped, not treated as empty:", err)
	}
	se.herdr.snapshot = json.RawMessage(`{"panes":{}}`)
	if _, err = se.s.Rescan(ctx, "local"); err == nil {
		t.Fatal("panes must be an array")
	}
	se.herdr.snapErr = errors.New("socket closed")
	if _, err = se.s.Rescan(ctx, "local"); err == nil {
		t.Fatal(err)
	}
}

func TestTheDaemonsOwnProbeWorkspaceIsFoundByIDNotByLabel(t *testing.T) {
	se := newScanEnv(t)
	se.probe.dumpErr = errors.New("no ps here")
	se.probeWS["wQ1795"] = true
	in := func(id, ws string) map[string]any {
		return map[string]any{"pane_id": id, "workspace_id": ws, "tab_id": ws + ":t1", "cwd": "/home/u", "agent": nil, "revision": 1}
	}
	complete, panes, err := se.s.ScanPanesSnapshot(context.Background(), "local", snapshotOf(in("w1:pB", "w1"), in("wQ1795:p1", "wQ1795")))
	if err != nil || panes != 1 || complete {
		t.Fatal(panes, complete, err)
	}
	if ids := strings.Join(se.strings("SELECT pane_id FROM panes ORDER BY pane_id"), ","); ids != "w1:pB" {
		t.Fatal(ids)
	}
	se.exec("UPDATE panes SET first_seen=? WHERE host='local' AND pane_id='w1:pB'", isoIn(-61*time.Second))
	if n := se.notify(); n != 1 {
		t.Fatal(n)
	}
}

func TestHandedOffAndForeignPanesOnASharedHostAreNotScanned(t *testing.T) {
	se := newScanEnv(t)
	se.probe.dumpErr = errors.New("no ps here")
	ctx := context.Background()
	snap := snapshotOf(pn("w1:mine", nil, 1), pn("w1:handed", nil, 1), pn("w1:foreign", nil, 1))
	se.footprint = coverFunc(func(p map[string]any) bool { return p["pane_id"] == "w1:handed" })
	se.owned, se.shared = coverFunc(func(p map[string]any) bool { return p["pane_id"] != "w1:foreign" }), true
	if _, n, err := se.s.ScanPanesSnapshot(ctx, "local", snap); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if ids := strings.Join(se.strings("SELECT pane_id FROM panes ORDER BY pane_id"), ","); ids != "w1:mine" {
		t.Fatal(ids)
	}
	se.shared = false
	if _, n, err := se.s.ScanPanesSnapshot(ctx, "local", snap); err != nil || n != 2 {
		t.Fatal("an unshared host scans every pane that is not handed off:", n, err)
	}
	se.footErr = errors.New("handoff table unreadable")
	if _, _, err := se.s.ScanPanesSnapshot(ctx, "local", snap); err == nil {
		t.Fatal("an unreadable handoff footprint fails the scan")
	}
	se.footErr, se.hosts.unknown = nil, true
	if _, _, err := se.s.ScanPanesSnapshot(ctx, "nowhere", snap); err == nil || err.Error() != "unknown host `nowhere`" {
		t.Fatal(err)
	}
}

func TestAdoptOnlyOptsAUserPaneIntoGCWhenAsked(t *testing.T) {
	se := newScanEnv(t)
	se.probe.dumpErr = errors.New("no ps here")
	ctx := context.Background()
	if _, err := se.s.scanHost(ctx, "local", []map[string]any{pn("w1:pU", nil, 1)}); err != nil {
		t.Fatal(err)
	}
	purpose := "使用者的 shell"
	if _, err := se.p.Adopt(ctx, "w1:pU", "local", AdoptIn{Purpose: &purpose}); err != nil {
		t.Fatal(err)
	}
	if got := se.scalar("SELECT gc_optin FROM panes WHERE pane_id='w1:pU'"); got != int64(0) {
		t.Fatal(got)
	}
	if _, err := se.p.Adopt(ctx, "w1:pU", "local", AdoptIn{AllowGC: true}); err != nil {
		t.Fatal(err)
	}
	if got := se.cols("SELECT gc_optin, purpose FROM panes WHERE pane_id='w1:pU'"); got != "[1 "+purpose+"]" {
		t.Fatal(got)
	}
}

func (se *scanEnv) idleShell(id string, pid int64) {
	old, output := isoIn(-8*time.Hour), isoIn(-7*time.Hour)
	se.exec("INSERT INTO panes (pane_id, host, workspace_id, tab_id, kind, owned_by, last_output_at, first_seen, last_seen) VALUES (?, 'local', 'w1', 'w1:t1', 'shell', 'bot', ?, ?, ?)",
		id, output, old, old)
	se.herdr.SetPane(ports.HerdrPaneInfo{ID: id, WorkspaceID: "w1", TabID: "w1:t1"})
	se.herdr.shells[id] = ports.HerdrPaneShell{ShellPID: &pid}
	se.probe.dump = fmt.Sprintf("  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager\n  %d   400  30000 -zsh\n---AM-ENV---\n  %d -zsh HERDR_PANE_ID=%s\n", pid, pid, id)
}

func TestACloseRefusalKeepsAnIdleGCPaneAndDraft(t *testing.T) {
	se := newScanEnv(t)
	se.idleShell("w1:pGC", 401)
	se.herdr.SetScreen("w1:pGC", "one\ntwo\nthree\n")
	ctx := context.Background()
	se.herdr.EnqueueErr("pane.close", errors.New("refused"))
	closed, err := se.s.GCPanes(ctx, "local")
	if err != nil || closed != 0 {
		t.Fatal(closed, err)
	}
	if se.rows("w1:pGC") != 1 || len(se.side.drafts) != 0 || len(se.side.announced) != 0 {
		t.Fatal("a refused close keeps the row and the draft for the next round")
	}
	closed, err = se.s.GCPanes(ctx, "local")
	if err != nil || closed != 1 {
		t.Fatal(closed, err)
	}
	if se.rows("w1:pGC") != 0 || strings.Join(se.side.drafts, ",") != "local/w1:pGC" || len(se.side.announced) != 1 {
		t.Fatal("closed: row gone, draft cleared, table announced once")
	}
	var read *portstest.RecordedHerdrCall
	for _, c := range se.herdr.CallsSnapshot() {
		if c.Method == "pane.read" {
			c := c
			read = &c
		}
	}
	if read == nil || read.Source != "recent_unwrapped" || read.Lines != 20 {
		t.Fatalf("the screen tail is read before closing: %+v", read)
	}
}

func TestGCRechecksTheLivePaneBeforeClosing(t *testing.T) {
	ctx := context.Background()
	for name, breakIt := range map[string]func(se *scanEnv){
		"a foreground program appeared": func(se *scanEnv) {
			pid := int64(401)
			se.herdr.shells["w1:pGC"] = ports.HerdrPaneShell{ShellPID: &pid, ForegroundProcesses: []ports.HerdrProcessInfo{{PID: i64p(999), Argv: []string{"vim"}}}}
		},
		"a listen port appeared":     func(se *scanEnv) { se.probe.ports = []uint16{3000} },
		"the process tree is gone":   func(se *scanEnv) { se.probe.dump = "" },
		"the process dump failed":    func(se *scanEnv) { se.probe.dumpErr = errors.New("ps timed out") },
		"herdr has no shell pid":     func(se *scanEnv) { se.herdr.shells["w1:pGC"] = ports.HerdrPaneShell{} },
		"the host cannot be reached": func(se *scanEnv) { se.p.deps.Hosts = paneHosts{err: errors.New("offline")} },
	} {
		t.Run(name, func(t *testing.T) {
			se := newScanEnv(t)
			se.idleShell("w1:pGC", 401)
			breakIt(se)
			closed, err := se.s.GCPanes(ctx, "local")
			if err != nil || closed != 0 || se.rows("w1:pGC") != 1 {
				t.Fatal(closed, err)
			}
			for _, c := range se.herdr.CallsSnapshot() {
				if c.Method == "pane.close" {
					t.Fatal("closed a pane that failed the live recheck")
				}
			}
		})
	}
}

type listenProbe struct {
	*fakeProbe
	err     error
	unknown bool
}

func (p listenProbe) ListenPorts(context.Context, ports.HostID, []int32) ([]uint16, bool, error) {
	return nil, !p.unknown, p.err
}

func closeCalls(se *scanEnv) int {
	n := 0
	for _, c := range se.herdr.CallsSnapshot() {
		if c.Method == "pane.close" {
			n++
		}
	}
	return n
}

func TestAPaneWhoseListenPortsCannotBeLookedUpIsNotClosed(t *testing.T) {
	ctx := context.Background()
	for name, probe := range map[string]listenProbe{
		"the lookup failed":        {err: errors.New("lsof timed out")},
		"the lookup has no answer": {unknown: true},
	} {
		t.Run(name, func(t *testing.T) {
			se := newScanEnv(t)
			se.idleShell("w1:pGC", 401)
			probe.fakeProbe = se.probe
			se.p.deps.Probe = probe
			closed, err := se.s.GCPanes(ctx, "local")
			if err != nil || closed != 0 || se.rows("w1:pGC") != 1 {
				t.Fatal("not knowing whether it listens is not the same as knowing it does not", closed, err)
			}
			if closeCalls(se) != 0 || len(se.side.drafts) != 0 || len(se.side.announced) != 0 {
				t.Fatal("nothing is sent to herdr and nothing is cleaned up", closeCalls(se), se.side.drafts, se.side.announced)
			}
		})
	}
}

func TestAClosedPaneWhoseRowCouldNotBeDeletedKeepsItsDraft(t *testing.T) {
	se := newScanEnv(t)
	se.idleShell("w1:pGC", 401)
	if _, err := se.raw.Exec("CREATE TRIGGER keep_pane_rows BEFORE DELETE ON panes BEGIN SELECT RAISE(ABORT, 'row is pinned'); END"); err != nil {
		t.Fatal(err)
	}
	closed, err := se.s.GCPanes(context.Background(), "local")
	if err != nil || closed != 0 {
		t.Fatal("a pane whose row is still there was not cleaned up, so it is not counted", closed, err)
	}
	if closeCalls(se) != 1 || se.rows("w1:pGC") != 1 {
		t.Fatal("premise: herdr closed the pane and the delete was refused", closeCalls(se), se.rows("w1:pGC"))
	}
	if len(se.side.drafts) != 0 || len(se.side.announced) != 0 {
		t.Fatal("the draft belongs to a row that still exists", se.side.drafts, se.side.announced)
	}
}

func TestAPaneWhoseOutputSignalNeverMovedIsNotIdleItIsUnmeasured(t *testing.T) {
	se := newScanEnv(t)
	old, later := "2026-09-01T01:00:00.000Z", "2026-09-01T05:00:00.000Z"
	bot, user, none := "bot", "user", "none"
	const sixH = 21600
	for _, c := range []struct {
		kind       string
		scratch    bool
		owned      *string
		optin      int64
		outAt      string
		idle       int64
		want, note string
	}{
		{"shell", false, &bot, 0, old, sixH, gcOutputUnmeasured, "never moved"},
		{"shell", false, &bot, 0, later, sixH, "", "moved and idle long enough"},
		{"service", false, &bot, 0, later, sixH, gcNotAShell, ""},
		{"shell", true, &none, 0, later, sixH, gcScratch, ""},
		{"shell", false, &user, 0, later, sixH, gcUserPane, ""},
		{"shell", false, &user, 1, later, sixH, "", "signed user pane"},
		{"shell", false, nil, 0, later, sixH, "", "no owner class"},
		{"shell", false, &bot, 0, db.Now(), sixH, gcRecentOutput, ""},
		{"shell", false, &bot, 0, isoIn(-sixH * time.Second), sixH + 5, gcRecentOutput, "just under the limit"},
		{"shell", false, &bot, 0, isoIn(-(sixH + 5) * time.Second), sixH, "", "just over the limit"},
		{"shell", false, &bot, 0, "garbled", sixH, gcRecentOutput, "an unreadable stamp counts as zero seconds"},
	} {
		if got := se.s.gcSkip(c.kind, c.scratch, c.owned, c.optin, c.outAt, old, c.idle); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.kind, c.note, got, c.want)
		}
	}
}

func TestTheScanRenamesTheChosenScratch(t *testing.T) {
	se := newScanEnv(t)
	pid := int64(401)
	se.herdr.SetPane(ports.HerdrPaneInfo{ID: "w1:pS", Label: "zsh"})
	se.herdr.shells["w1:pS"] = ports.HerdrPaneShell{ShellPID: &pid}
	se.probe.dump = "  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager\n  401   400  30000 -zsh\n---AM-ENV---\n  401 -zsh HERDR_PANE_ID=w1:pS\n"
	ctx := context.Background()
	renames := func() (out []string) {
		for _, c := range se.herdr.CallsSnapshot() {
			if c.Method == "pane.rename" {
				out = append(out, c.PaneID+"="+c.Text)
			}
		}
		return out
	}
	p := map[string]any{"pane_id": "w1:pS", "workspace_id": "w1", "tab_id": "t1", "cwd": "/home/u", "label": "zsh", "revision": json.Number("1")}
	scan, err := se.s.scanHost(ctx, "local", []map[string]any{p})
	if err != nil || !scan.Complete || strings.Join(renames(), ",") != "w1:pS=scratch" {
		t.Fatal(scan, err, renames())
	}
	if got := se.cols("SELECT kind, owned_by, scratch, label FROM panes WHERE pane_id='w1:pS'"); got != "[shell none 1 zsh]" {
		t.Fatal(got)
	}
	se.settings.ScratchName = ""
	if _, err := se.s.scanHost(ctx, "local", []map[string]any{p}); err != nil || len(renames()) != 1 {
		t.Fatal("an empty scratch name renames nothing:", renames())
	}
	se.settings.ScratchName = "zsh"
	if _, err := se.s.scanHost(ctx, "local", []map[string]any{p}); err != nil || len(renames()) != 1 {
		t.Fatal("a pane already carrying the name is left alone:", renames())
	}
}

func TestAForegroundCwdWinsOverThePaneCwdForTheProjectFallback(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	p := map[string]any{"pane_id": "w1:pF", "workspace_id": "w1", "tab_id": "t1", "cwd": "/home/u", "foreground_cwd": "/tmp/p1/web", "revision": json.Number("1")}
	se.record([]map[string]any{p}, map[string]*paneObserved{"w1:pF": idleObs()})
	if got := se.cols("SELECT owned_by, project_id, cwd FROM panes WHERE pane_id='w1:pF'"); got != "[user p1 /home/u]" {
		t.Fatal(got)
	}
	p["foreground_cwd"] = nil
	p["cwd"] = "/tmp/p1"
	se.record([]map[string]any{p}, map[string]*paneObserved{"w1:pF": idleObs()})
	if got := se.cols("SELECT owned_by, project_id FROM panes WHERE pane_id='w1:pF'"); got != "[none <nil>]" {
		t.Fatal("a present but null foreground_cwd does not fall back to cwd, like serde's get().or_else():", got)
	}
}

func TestThePaneScannerSleepsSixtySecondsAndSkipsDisconnectedHosts(t *testing.T) {
	se := newScanEnv(t)
	se.probe.dumpErr = errors.New("no ps here")
	se.hosts.names = []string{"local", "far"}
	se.hosts.down["far"] = true
	se.herdr.snapshot = snapshotOf(pn("w1:p1", nil, 1))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		se.s.Run(ctx)
		close(done)
	}()
	se.clock.BlockUntilWaiters(1)
	if se.count("SELECT COUNT(*) FROM panes") != 0 {
		t.Fatal("nothing is scanned before the first interval")
	}
	se.clock.Advance(59 * time.Second)
	if se.count("SELECT COUNT(*) FROM panes") != 0 {
		t.Fatal("59 seconds is not a full interval")
	}
	se.clock.Advance(time.Second)
	se.clock.BlockUntilWaiters(1)
	if got := strings.Join(se.strings("SELECT host || '/' || pane_id FROM panes"), ","); got != "local/w1:p1" {
		t.Fatal("only the connected host is scanned:", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the scanner did not stop on cancel")
	}
}

func TestAnIncompletePaneScanFailsClosed(t *testing.T) {
	se := newScanEnv(t)
	full := se.s.deps
	for name, strip := range map[string]func(d *ScanDeps){
		"panes":     func(d *ScanDeps) { d.Panes = nil },
		"herdr":     func(d *ScanDeps) { d.Herdr = nil },
		"hosts":     func(d *ScanDeps) { d.Hosts = nil },
		"footprint": func(d *ScanDeps) { d.Footprint = nil },
		"owned":     func(d *ScanDeps) { d.Owned = nil },
		"probe":     func(d *ScanDeps) { d.IsOurs = nil },
		"inbox":     func(d *ScanDeps) { d.Inbox = nil },
		"settings":  func(d *ScanDeps) { d.Settings = nil },
		"clock":     func(d *ScanDeps) { d.Clock = nil },
	} {
		d := full
		strip(&d)
		if _, err := NewPaneScan(d); !errors.Is(err, ErrNotReady) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var zero *PaneScan
	ctx := context.Background()
	if _, _, err := zero.ScanPanesSnapshot(ctx, "local", nil); !errors.Is(err, ErrNotReady) {
		t.Error(err)
	}
	if _, err := zero.GCPanes(ctx, "local"); !errors.Is(err, ErrNotReady) {
		t.Error(err)
	}
	if err := zero.NotifyUnownedAndOrphans(ctx, "local"); !errors.Is(err, ErrNotReady) {
		t.Error(err)
	}
	if err := zero.NotePurpose(ctx, "local", "p", db.Bot{}, ""); !errors.Is(err, ErrNotReady) {
		t.Error(err)
	}
	if _, err := zero.Rescan(ctx, "local"); !errors.Is(err, ErrNotReady) {
		t.Error(err)
	}
	zero.Run(ctx)
	if _, err := (StoreInbox{}).PushPaneInbox(ctx, "k", "e", nil); !errors.Is(err, ErrNotReady) {
		t.Error(err)
	}
}

func TestANotificationThatCannotBePushedIsNotMarkedAsSent(t *testing.T) {
	se := newScanEnv(t)
	aged := isoIn(-61 * time.Second)
	se.exec("INSERT INTO panes (pane_id, host, kind, owned_by, last_output_at, first_seen, last_seen) VALUES ('w1:pX','local','shell','none',?,?,?)", aged, aged, aged)
	se.hide("supervisor_inbox")
	_, err := se.s.NotifyCount(context.Background(), "local")
	se.unhide("supervisor_inbox")
	if err == nil {
		t.Fatal("an inbox failure is reported")
	}
	if got := se.cols("SELECT unowned_notified_at FROM panes WHERE pane_id='w1:pX'"); got != "[<nil>]" {
		t.Fatal("the marker is only written after the push:", got)
	}
	if n := se.notify(); n != 1 {
		t.Fatal("the next round retries:", n)
	}
}

func stripSQLComments(src string) string {
	var keep []string
	for _, line := range strings.Split(src, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		keep = append(keep, line)
	}
	return collapseSpace(strings.Join(keep, "\n"))
}

func TestPaneScanSQLMatchesTheRustCoreVerbatim(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../../daemon/src/panes.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := stripSQLComments(string(raw))
	for name, stmt := range map[string]string{
		"sqlScanPrevScratch":    sqlScanPrevScratch,
		"sqlScanDeleteAll":      sqlScanDeleteAll,
		"sqlScanDeleteGone":     strings.Replace(sqlScanDeleteGone, "%s", "{keep}", 1),
		"sqlScanPrev":           sqlScanPrev,
		"sqlScanTouch":          sqlScanTouch,
		"sqlScanInsertBlind":    sqlScanInsertBlind,
		"sqlScanInsertDeferred": sqlScanInsertDeferred,
		"sqlScanUpsert":         sqlScanUpsert,
		"sqlScanCandidates":     sqlScanCandidates,
		"sqlScanSetScratch":     sqlScanSetScratch,
		"sqlPurposeUpsert":      sqlPurposeUpsert,
		"sqlPurposeClaim":       sqlPurposeClaim,
		"sqlGCRows":             sqlGCRows,
		"sqlNotifyRows":         sqlNotifyRows,
		"sqlNotifyMark":         strings.Replace(sqlNotifyMark, "%s", "{column}", 1),
	} {
		if !strings.Contains(src, `"`+collapseSpace(stmt)+`"`) {
			t.Errorf("%s is not verbatim in panes.rs: %s", name, stmt)
		}
	}
	for _, s := range []string{
		`const RESCAN_INTERVAL: std::time::Duration = std::time::Duration::from_secs(60);`,
		`const CLAIM_WINDOW_SECS: i64 = 60;`,
		`const UNOWNED_PANE_NOTIFICATION_GRACE_SECS: i64 = 60;`,
		`("pane_orphaned", "orphan_notified_at", "` + msgPaneOrphaned + `")`,
		`("pane_unowned", "unowned_notified_at", "` + msgPaneUnowned + `")`,
		`let key = format!("{event}:{host}:{pane_id}:{first_seen}");`,
		`"host": host, "pane_id": pane_id, "kind": kind, "workspace_id": ws, "foreground": fg, "listen_ports": ports, "last_output_at": last_output_at, "owner_bot_id": owner, "project_id": bound, "message": message,`,
		`anyhow::bail!("session.snapshot on host ` + "`{host}`" + ` has no ` + "`panes`" + `; skipping the pane scan");`,
		`.pane_read(pane_id, "recent_unwrapped", log_lines)`,
		`return Some("not_a_shell");`, `return Some("scratch");`, `return Some("user_pane");`, `return Some("recent_output");`, `return Some("output_unmeasured");`,
		`if adopted != 0 || owned_by == "user" || owner.as_deref().is_some_and(|o| o != reporter) {`,
		`let cwd = p.get("foreground_cwd").or_else(|| p.get("cwd")).and_then(Value::as_str).unwrap_or("");`,
	} {
		if !strings.Contains(src, collapseSpace(s)) {
			t.Errorf("panes.rs drifted: %s", s)
		}
	}
	if rescanInterval != 60*time.Second || claimWindow != 60*time.Second || unownedNotifyGrace != 60*time.Second {
		t.Error("pane scan timing drifted")
	}
	p8 := readRustSource(t, "../../../../daemon/src/app_ports_p8.rs")
	if !strings.Contains(p8, `crate::supervisor_inbox::push_inbox(&self.db, key, event, None, None, None, payload)`) {
		t.Error("push_pane_inbox drifted")
	}
}

func TestTheProjectBindingAndOwnerComeFromThePaneEnvironment(t *testing.T) {
	t.Parallel()
	bound, ok := memproc.PaneFactsForShell("  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager\n  401   400  30000 /bin/zsh -l\n---AM-ENV---\n  401 /bin/zsh -l HERDR_PANE_ID=w1:pE AM_BOT_ID=b1 AM_PROJECT_ID=p1\n", "w1:pE", 401)
	if !ok || strings.Join(bound.ProjectIDs, ",") != "p1" || strings.Join(bound.BotIDs, ",") != "b1" || !bound.EnvSeen {
		t.Fatalf("%+v", bound)
	}
	dump := "  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager\n  401   400  30000 /bin/zsh -l\n  402   401 820000 node /x/dev-server.js\n  410   400  20000 /bin/zsh -l\n" +
		"---AM-ENV---\n  401 /bin/zsh -l HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1\n  402 node HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1\n  410 /bin/zsh -l HERDR_PANE_ID=w1:p9\n"
	owned, ok := memproc.PaneFactsForShell(dump, "w1:p1", 401)
	if !ok || strings.Join(owned.BotIDs, ",") != "b1" || owned.ShellOnly || owned.Foreground == nil || !strings.Contains(*owned.Foreground, "dev-server.js") {
		t.Fatalf("%+v", owned)
	}
	user, ok := memproc.PaneFactsForShell(dump, "w1:p9", 410)
	if !ok || len(user.BotIDs) != 0 || !user.ShellOnly || classify(user.Foreground, nil) != "shell" {
		t.Fatalf("a pane the user opened belongs to no bot: %+v", user)
	}
}

func TestTheClaimWindowIncludesExactlySixtySeconds(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	b1 := se.fetchBot("b1")
	now := se.clock.Now().UTC()
	for id, age := range map[string]time.Duration{"w1:edge": 60 * time.Second, "w1:past": 60*time.Second + time.Millisecond} {
		stamp := now.Add(-age).Format("2006-01-02T15:04:05.000Z")
		se.exec("INSERT INTO panes (pane_id, host, kind, last_output_at, first_seen, last_seen) VALUES (?,'local','shell',?,?,?)", id, stamp, stamp, stamp)
		if err := se.s.NotePurpose(context.Background(), "local", id, b1, "p"); err != nil {
			t.Fatal(err)
		}
	}
	if got := se.cols("SELECT owner_bot_id FROM panes WHERE pane_id='w1:edge'"); got != "[b1]" {
		t.Fatalf("sixty seconds is still inside the window: %s", got)
	}
	if got := se.cols("SELECT owner_bot_id FROM panes WHERE pane_id='w1:past'"); got != "[<nil>]" {
		t.Fatalf("one millisecond later is outside: %s", got)
	}
}

func TestTheLastOfTwoEquallyLongProjectPathsWins(t *testing.T) {
	t.Parallel()
	if got, ok := ProjectForCwd("/a/x", [][2]string{{"p1", "/a"}, {"p2", "/a/"}}); got != "p2" || !ok {
		t.Fatalf("max_by_key keeps the last maximum: %q", got)
	}
	if got, _ := ProjectForCwd("/a/b/x", [][2]string{{"deep", "/a/b"}, {"shallow", "/a"}}); got != "deep" {
		t.Fatalf("the longest prefix wins whatever the order: %q", got)
	}
}

func TestAScratchThatGainsAnOwnerLosesTheFlag(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	flagged := func() string {
		return strings.Join(se.strings("SELECT pane_id FROM panes WHERE host='local' AND scratch=1"), ",")
	}
	se.record([]map[string]any{labeled("w1:pA", "scratch")}, map[string]*paneObserved{"w1:pA": idleObs()})
	if flagged() != "w1:pA" {
		t.Fatal(flagged())
	}
	out := se.record([]map[string]any{pnAt("w1:pA", "t1", "/tmp/p1")}, map[string]*paneObserved{"w1:pA": obs("", "b1", "p1")})
	if flagged() != "" || out.RenameScratch != nil {
		t.Fatalf("with no candidate and nothing reserved the flag is cleared: %q %+v", flagged(), out)
	}
}

func TestAPaneWhoseRememberedOwnerIsGoneIsNotAnOrphanWithoutItsEnvironment(t *testing.T) {
	se := newScanEnv(t)
	se.projectAndBot()
	stamp := db.Now()
	se.exec("INSERT INTO panes (pane_id, host, kind, owner_bot_id, cwd, last_output_at, first_seen, last_seen) VALUES ('w1:pX','local','shell','b1','/elsewhere',?,?,?)", stamp, stamp, stamp)
	se.exec("UPDATE bots SET deleted_at=? WHERE id='b1'", stamp)
	blind := &paneObserved{Facts: memproc.PaneFacts{PIDs: []int32{1}, ShellOnly: true}}
	se.record([]map[string]any{pnAt("w1:pX", "t1", "/elsewhere")}, map[string]*paneObserved{"w1:pX": blind})
	if got := se.cols("SELECT owned_by, orphaned, owner_bot_id, project_id FROM panes WHERE pane_id='w1:pX'"); got != "[none 0 b1 <nil>]" {
		t.Fatalf("only an owner read from the pane environment makes an orphan: %s", got)
	}
	se.record([]map[string]any{pnAt("w1:pX", "t1", "/elsewhere")}, map[string]*paneObserved{"w1:pX": obs("", "b1", "")})
	if got := se.cols("SELECT owned_by, orphaned, owner_bot_id FROM panes WHERE pane_id='w1:pX'"); got != "[bot 1 b1]" {
		t.Fatalf("the environment names a deleted bot: %s", got)
	}
}
