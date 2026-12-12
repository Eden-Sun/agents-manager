package herdrintegration

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const sampleStatus = `pi: not installed (/home/u/.pi/agent/extensions/herdr-agent-state.ts)
claude: outdated (v8 < v11) (/home/u/.claude/hooks/herdr-agent-state.sh)
codex: outdated (v8 < v10) (/home/u/.codex/herdr-agent-state.sh)
antigravity-cli: not installed (/home/u/.gemini/config/hooks/herdr-agent-state.sh)
grok: not installed (/home/u/.grok/hooks/herdr-agent-state.sh)
letta (experimental): not installed (/home/u/.letta/hooks/herdr-agent-session.sh)
`

const afterGrok = "grok: current (v3) (/home/u/.grok/hooks/herdr-agent-state.sh)\n" +
	"antigravity-cli: not installed (/home/u/.gemini/config/hooks/herdr-agent-state.sh)\n" +
	"claude: outdated (v8 < v11) (/c)\n" +
	"codex: outdated (v8 < v10) (/x)\n"

type installCall struct {
	host string
	name string
}

type fakeOps struct {
	status       map[string]string
	installs     []installCall
	afterInstall string
	failInstall  bool
	onInstall    func(host, name string)
}

func newFakeOps(host, out string) *fakeOps {
	return &fakeOps{status: map[string]string{host: out}}
}

func (f *fakeOps) Status(_ context.Context, host string) (string, error) {
	if out, ok := f.status[host]; ok {
		return out, nil
	}
	return "", errors.New("ssh 逾時")
}

func (f *fakeOps) Install(_ context.Context, host, name string) (string, error) {
	f.installs = append(f.installs, installCall{host, name})
	if f.onInstall != nil {
		f.onInstall(host, name)
	}
	if f.failInstall {
		return "", errors.New("permission denied")
	}
	if f.afterInstall != "" {
		f.status[host] = f.afterInstall
		f.afterInstall = ""
	}
	return "installed", nil
}

func login(pairs ...Login) map[Login]bool {
	out := map[Login]bool{}
	for _, p := range pairs {
		out[p] = true
	}
	return out
}

func snapFor(t *testing.T, w *Watch, host string) map[string]any {
	t.Helper()
	for _, s := range w.Snapshot() {
		m := s.(map[string]any)
		if m["host"] == host {
			return m
		}
	}
	t.Fatalf("no snapshot for %s", host)
	return nil
}

func itemsOf(t *testing.T, m map[string]any) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, it := range m["items"].([]any) {
		out = append(out, it.(map[string]any))
	}
	return out
}

func itemNamed(t *testing.T, items []map[string]any, name string) map[string]any {
	t.Helper()
	for _, it := range items {
		if it["name"] == name {
			return it
		}
	}
	t.Fatalf("no item %s", name)
	return nil
}

func rowNamed(t *testing.T, w *Watch, host, name string) Row {
	t.Helper()
	items, _ := w.read(host)
	for _, r := range items {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no row %s on %s", name, host)
	return Row{}
}

func lcOf(err error) *ports.LcError {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc
	}
	return nil
}

func verOf(p *uint32) int {
	if p == nil {
		return -1
	}
	return int(*p)
}

var local = []Host{{Name: "local", Connected: true}}

func TestParseStatusKeepsOnlyTrackedInFixedOrderWithVersionsAndPaths(t *testing.T) {
	rows := ParseStatus(sampleStatus)
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	if !reflect.DeepEqual(names, []string{"claude", "codex", "antigravity-cli", "grok"}) {
		t.Fatalf("names = %v, want tracked only in fixed order (pi and letta are not listed)", names)
	}
	if rows[0].State != StateOutdated || verOf(rows[0].InstalledVersion) != 8 || verOf(rows[0].RequiredVersion) != 11 {
		t.Fatalf("claude = %+v", rows[0])
	}
	if rows[0].Path == nil || *rows[0].Path != "/home/u/.claude/hooks/herdr-agent-state.sh" {
		t.Fatalf("claude path = %v", rows[0].Path)
	}
	if verOf(rows[1].InstalledVersion) != 8 || verOf(rows[1].RequiredVersion) != 10 {
		t.Fatalf("codex versions = %d/%d", verOf(rows[1].InstalledVersion), verOf(rows[1].RequiredVersion))
	}
	if rows[2].State != StateNotInstalled || rows[2].InstalledVersion != nil || rows[2].RequiredVersion != nil {
		t.Fatalf("antigravity-cli = %+v", rows[2])
	}
	if rows[3].State != StateNotInstalled {
		t.Fatalf("grok state = %s", rows[3].State)
	}
}

func TestParseStatusReadsCurrentAndFlagsAnUnrecognisedStateAsUnknownNotCurrent(t *testing.T) {
	rows := ParseStatus("claude: current (v11) (/h/.claude/hooks/x.sh)\ncodex: wedged somehow (/h/.codex/x.sh)\n")
	if rows[0].State != StateCurrent || verOf(rows[0].InstalledVersion) != 11 || verOf(rows[0].RequiredVersion) != 11 {
		t.Fatalf("claude = %+v", rows[0])
	}
	if rows[1].State != StateUnknown {
		t.Fatalf("an unrecognised state must not read as current: %s", rows[1].State)
	}
	if rows[1].Detail == nil || *rows[1].Detail != "wedged somehow (/h/.codex/x.sh)" {
		t.Fatalf("detail = %v", rows[1].Detail)
	}
	if got := ParseStatus(""); len(got) != 0 {
		t.Fatalf("empty output parsed to %v", got)
	}
	if got := ParseStatus("garbage without colon\n"); len(got) != 0 {
		t.Fatalf("a line without a colon parsed to %v", got)
	}
}

func TestSweepRecordsEachHostKeepsOldItemsOnFailureAndDropsRemovedHosts(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus)
	hosts := []Host{{Name: "local", Connected: true}, {Name: "mac_builder"}, {Name: "gone", Connected: true}}
	w.Sweep(context.Background(), ops, hosts)

	local := snapFor(t, w, "local")
	if n := len(itemsOf(t, local)); n != 4 || local["error"] != nil {
		t.Fatalf("local: items=%d error=%v", n, local["error"])
	}
	mac := snapFor(t, w, "mac_builder")
	if mac["error"] != "主機未連線" || len(itemsOf(t, mac)) != 0 {
		t.Fatalf("mac_builder = %v", mac)
	}
	if got := snapFor(t, w, "gone")["error"]; got != "ssh 逾時" {
		t.Fatalf("a read failure is an error, not 'no integration': %v", got)
	}

	ops.status = map[string]string{}
	w.Sweep(context.Background(), ops, []Host{{Name: "local", Connected: true}, {Name: "mac_builder"}})
	snaps := w.Snapshot()
	if len(snaps) != 2 {
		t.Fatalf("removed host still listed: %d snapshots", len(snaps))
	}
	local = snapFor(t, w, "local")
	if local["error"] != "ssh 逾時" {
		t.Fatalf("local error = %v", local["error"])
	}
	if n := len(itemsOf(t, local)); n != 4 {
		t.Fatalf("a failed sweep must keep the last result: items=%d", n)
	}
}

func TestInstallRunsOnlyForAnOutdatedTrackedNameThenRereadsTheRealState(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus)
	ops.afterInstall = "claude: current (v11) (/home/u/.claude/hooks/herdr-agent-state.sh)\ncodex: outdated (v8 < v10) (/home/u/.codex/x.sh)\n"
	w.Sweep(context.Background(), ops, local)

	out, err := w.Install(context.Background(), ops, "local", "claude", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out["state"] != StateCurrent {
		t.Fatalf("result state = %v, want the state re-read after the install", out["state"])
	}
	if !reflect.DeepEqual(ops.installs, []installCall{{"local", "claude"}}) {
		t.Fatalf("installs = %v", ops.installs)
	}
	if len(w.installing) != 0 {
		t.Fatal("the install slot must be released when the install is done")
	}
	if rowNamed(t, w, "local", "claude").State != StateCurrent || rowNamed(t, w, "local", "codex").State != StateOutdated {
		t.Fatal("snapshot after the re-read is wrong")
	}
}

func TestInstallRefusesUntrackedNotInstalledCurrentAndNeverSeenWithoutRunningAnything(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus+"claude: current (v11) (/x/y.sh)\n")
	reason := func(err error) string {
		lc := lcOf(err)
		if lc == nil || lc.Kind != ports.LcConflict {
			t.Fatalf("want a 409 conflict, got %v", err)
		}
		return lc.Body["reason"].(string)
	}

	_, err := w.Install(context.Background(), ops, "local", "codex", nil)
	if got := reason(err); got != "state_unknown" {
		t.Fatalf("before any sweep, reason = %s, want state_unknown", got)
	}

	w.Sweep(context.Background(), ops, local)
	for _, bad := range []string{"pi", "claude; rm -rf ~", "", "../x"} {
		_, err := w.Install(context.Background(), ops, "local", bad, nil)
		if lc := lcOf(err); lc == nil || lc.Kind != ports.LcBad {
			t.Fatalf("%q: want 400 bad request, got %v", bad, err)
		}
	}
	_, err = w.Install(context.Background(), ops, "local", "grok", nil)
	if got := reason(err); got != "not_installed" {
		t.Fatalf("grok without login: reason = %s", got)
	}
	_, err = w.Install(context.Background(), ops, "local", "claude", nil)
	if got := reason(err); got != "already_current" {
		t.Fatalf("claude current: reason = %s", got)
	}
	if len(ops.installs) != 0 {
		t.Fatalf("refused requests ran installs: %v", ops.installs)
	}
}

func TestInstallFailureReleasesTheSlotAndASecondInstallOnABusyHostIs409(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus)
	ops.failInstall = true
	w.Sweep(context.Background(), ops, local)

	_, err := w.Install(context.Background(), ops, "local", "codex", nil)
	if lc := lcOf(err); lc == nil || lc.Kind != ports.LcUpstream || !strings.Contains(lc.Message, "permission denied") {
		t.Fatalf("a failed install is an upstream error with the reason: %v", err)
	}
	if len(w.installing) != 0 {
		t.Fatal("a failed install must release the host, or it can never be installed again")
	}
	if rowNamed(t, w, "local", "codex").State != StateOutdated {
		t.Fatal("a failed install must not change the snapshot")
	}

	w.installing["local"] = true
	_, err = w.Install(context.Background(), ops, "local", "codex", nil)
	if lc := lcOf(err); lc == nil || lc.Kind != ports.LcConflict || lc.Body["reason"] != reasonInstallInProgress {
		t.Fatalf("second install on a busy host: %v, want 409 install_in_progress", err)
	}
}

func TestAutoInstallRunsOnlyForALoggedInGrokOrAgyThatIsNotInstalled(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus)
	ops.afterInstall = afterGrok
	w.Sweep(context.Background(), ops, local)

	out := w.AutoInstall(context.Background(), ops, local, login(
		Login{"local", "grok"}, Login{"local", "claude"}, Login{"local", "codex"}))
	if !reflect.DeepEqual(ops.installs, []installCall{{"local", "grok"}}) {
		t.Fatalf("installs = %v, want grok only (claude/codex are not auto targets; agy is not logged in)", ops.installs)
	}
	if len(out) != 1 || !out[0].OK || out[0].Error != nil || out[0].State == nil || *out[0].State != StateCurrent {
		t.Fatalf("outcomes = %+v", out)
	}
	if len(w.installing) != 0 {
		t.Fatal("the auto install must release the slot")
	}
	if rowNamed(t, w, "local", "grok").State != StateCurrent {
		t.Fatal("grok must be re-read right after the install")
	}
	items := itemsOf(t, snapFor(t, w, "local"))
	ai, ok := itemNamed(t, items, "grok")["auto_install"].(map[string]any)
	if !ok || ai["ok"] != true {
		t.Fatalf("grok auto_install = %v", itemNamed(t, items, "grok")["auto_install"])
	}
	if _, has := itemNamed(t, items, "antigravity-cli")["auto_install"]; has {
		t.Fatal("antigravity-cli was not tried and must not carry an auto_install record")
	}
}

func TestAutoInstallWithoutALoginOrAFreshStatusOrAConnectionRunsNothing(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus)
	hosts := []Host{{Name: "local", Connected: true}, {Name: "mac_builder"}}
	w.Sweep(context.Background(), ops, hosts)
	if out := w.AutoInstall(context.Background(), ops, hosts, nil); len(out) != 0 {
		t.Fatalf("no login: %v", out)
	}
	if out := w.AutoInstall(context.Background(), ops, hosts, login(Login{"mac_builder", "grok"})); len(out) != 0 {
		t.Fatalf("a host that is not connected: %v", out)
	}

	ops.status = map[string]string{}
	w.Sweep(context.Background(), ops, local)
	if out := w.AutoInstall(context.Background(), ops, local, login(Login{"local", "grok"})); len(out) != 0 {
		t.Fatalf("a failed status read must not install: %v", out)
	}
	if len(ops.installs) != 0 {
		t.Fatalf("installs = %v", ops.installs)
	}
	for _, s := range w.Snapshot() {
		for _, it := range itemsOf(t, s.(map[string]any)) {
			if _, has := it["auto_install"]; has {
				t.Fatalf("no auto_install record expected: %v", it)
			}
		}
	}
}

func TestAutoInstallTriesEachHostAndFamilyOnceAndDoesNotRetryAFailure(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus)
	ops.failInstall = true
	w.Sweep(context.Background(), ops, local)
	logged := login(Login{"local", "grok"}, Login{"local", "agy"})

	first := w.AutoInstall(context.Background(), ops, local, logged)
	if len(first) != 2 {
		t.Fatalf("grok and agy each get one try: %d outcomes", len(first))
	}
	for _, o := range first {
		if o.OK || o.Error == nil || !strings.Contains(*o.Error, "permission denied") {
			t.Fatalf("outcome = %+v", o)
		}
	}
	if len(w.installing) != 0 {
		t.Fatal("a failed auto install must release the slot")
	}

	w.Sweep(context.Background(), ops, local)
	if again := w.AutoInstall(context.Background(), ops, local, logged); len(again) != 0 {
		t.Fatalf("a failed auto install must not be retried in this process: %v", again)
	}
	if len(ops.installs) != 2 {
		t.Fatalf("installs = %v, want exactly one per family", ops.installs)
	}
	grok := itemNamed(t, itemsOf(t, snapFor(t, w, "local")), "grok")["auto_install"].(map[string]any)
	if grok["ok"] != false || !strings.Contains(grok["error"].(string), "permission denied") {
		t.Fatalf("grok auto_install = %v", grok)
	}
}

func TestAutoInstallLeavesABusyHostForTheNextRoundInsteadOfUsingUpItsTry(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus)
	w.Sweep(context.Background(), ops, local)
	logged := login(Login{"local", "grok"})

	w.installing["local"] = true
	if out := w.AutoInstall(context.Background(), ops, local, logged); len(out) != 0 {
		t.Fatalf("a busy host must not be installed into: %v", out)
	}
	if len(ops.installs) != 0 {
		t.Fatal("a manual install holding the host must not be jumped")
	}
	delete(w.installing, "local")
	if out := w.AutoInstall(context.Background(), ops, local, logged); len(out) != 1 {
		t.Fatalf("the try must still be there once the host is free: %d", len(out))
	}
}

func TestManualInstallOfAMissingIntegrationIsAllowedOnlyForALoggedInGrokOrAgy(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus)
	ops.afterInstall = afterGrok
	w.Sweep(context.Background(), ops, local)
	conflictOf := func(out map[string]any, err error) *ports.LcError {
		lc := lcOf(err)
		if lc == nil || lc.Kind != ports.LcConflict {
			t.Fatalf("want 409, got out=%v err=%v", out, err)
		}
		return lc
	}

	_, err := w.Install(context.Background(), ops, "local", "grok", nil)
	lc := conflictOf(nil, err)
	if lc.Body["reason"] != "not_installed" || lc.Body["logged_in"] != false {
		t.Fatalf("body = %v", lc.Body)
	}
	if !strings.Contains(lc.Body["message"].(string), "沒有登入") {
		t.Fatalf("message = %v", lc.Body["message"])
	}
	_, err = w.Install(context.Background(), ops, "local", "antigravity-cli", login(Login{"mac_builder", "agy"}))
	conflictOf(nil, err)
	if len(ops.installs) != 0 {
		t.Fatalf("refused installs ran: %v", ops.installs)
	}

	w.installing["local"] = true
	_, err = w.Install(context.Background(), ops, "local", "grok", login(Login{"local", "grok"}))
	if lc := conflictOf(nil, err); lc.Body["reason"] != reasonInstallInProgress {
		t.Fatalf("busy reason = %v", lc.Body["reason"])
	}
	delete(w.installing, "local")

	out, err := w.Install(context.Background(), ops, "local", "grok", login(Login{"local", "grok"}))
	if err != nil {
		t.Fatal(err)
	}
	if out["state"] != StateCurrent {
		t.Fatalf("state = %v", out["state"])
	}
	if !reflect.DeepEqual(ops.installs, []installCall{{"local", "grok"}}) {
		t.Fatalf("installs = %v", ops.installs)
	}
}

func TestManualInstallOfAMissingClaudeOrCodexStaysConflictEvenWhenLoggedIn(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", "claude: not installed (/c)\ncodex: not installed (/x)\n")
	w.Sweep(context.Background(), ops, local)
	logged := login(Login{"local", "claude"}, Login{"local", "codex"})
	for _, name := range []string{"claude", "codex"} {
		_, err := w.Install(context.Background(), ops, "local", name, logged)
		lc := lcOf(err)
		if lc == nil || lc.Kind != ports.LcConflict || lc.Body["reason"] != "not_installed" {
			t.Fatalf("%s: %v", name, err)
		}
		if _, has := lc.Body["logged_in"]; has {
			t.Fatalf("%s: claude/codex are not auto targets and must not carry logged_in: %v", name, lc.Body)
		}
	}
	if len(ops.installs) != 0 {
		t.Fatalf("installs = %v", ops.installs)
	}
}

func TestAFailedRereadAfterInstallReportsNoStateAndTheRealReasonNotTheOldRow(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus)
	w.Sweep(context.Background(), ops, local)
	ops.status = map[string]string{}
	out := w.AutoInstall(context.Background(), ops, local, login(Login{"local", "grok"}))
	if len(out) != 1 {
		t.Fatalf("outcomes = %+v", out)
	}
	if out[0].OK || out[0].State != nil {
		t.Fatalf("outcome = %+v", out[0])
	}
	if out[0].Error == nil || !strings.Contains(*out[0].Error, "重讀狀態失敗") || !strings.Contains(*out[0].Error, "ssh 逾時") {
		t.Fatalf("error = %v", out[0].Error)
	}

	w = NewWatch()
	ops = newFakeOps("local", sampleStatus)
	w.Sweep(context.Background(), ops, local)
	ops.status = map[string]string{}
	res, err := w.Install(context.Background(), ops, "local", "grok", login(Login{"local", "grok"}))
	if err != nil {
		t.Fatal(err)
	}
	if res["state"] != nil || res["integration"] != nil {
		t.Fatalf("result = %v", res)
	}
	if rr, _ := res["reread_error"].(string); !strings.Contains(rr, "ssh 逾時") {
		t.Fatalf("reread_error = %v", res["reread_error"])
	}
}
