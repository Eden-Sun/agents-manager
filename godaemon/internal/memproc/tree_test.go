package memproc

import (
	"encoding/base64"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const daemonExe = "agents-managerd-go"

var testDaemonExes = []string{daemonExe}

func rowByPID(t *testing.T, rows []MemProcess, pid int32) MemProcess {
	t.Helper()
	for _, r := range rows {
		if r.PID == pid {
			return r
		}
	}
	t.Fatalf("row %d missing from %+v", pid, rows)
	return MemProcess{}
}

func linuxEnvDump(record string) string {
	tree, _, _ := strings.Cut(dumpFixture, "---AM-ENV---\n")
	return tree + "---AM-ENV---\n---AM-LINUX-ENV---\n" + record + "\n"
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestPidsInPaneRespectsTheHerdrSession(t *testing.T) {
	rec := func(pid int, env string) string { return "  " + strconv.Itoa(pid) + " NUL:" + b64(env) }
	dump := linuxEnvDump(strings.Join([]string{
		rec(402, "HERDR_PANE_ID=wX:p1B\x00HERDR_SESSION=agents-manager\x00"),
		rec(403, "HERDR_PANE_ID=wX:p1B\x00HERDR_SESSION=other\x00"),
		rec(404, "HERDR_PANE_ID=wX:p1B\x00"),
		rec(405, "HERDR_PANE_ID=wX:p1C\x00HERDR_SESSION=agents-manager\x00"),
	}, "\n"))
	ags := "agents-manager"
	if got := PidsInPane(dump, "wX:p1B", &ags); !reflect.DeepEqual(got, []int32{402, 404}) {
		t.Fatalf("with session: %v", got)
	}
	if got := PidsInPane(dump, "wX:p1B", nil); !reflect.DeepEqual(got, []int32{402, 403, 404}) {
		t.Fatalf("without session: %v", got)
	}
	if got := PidsInPane(dumpFixture, "w2:p1", nil); !reflect.DeepEqual(got, []int32{404, 405}) {
		t.Fatalf("fixture: %v", got)
	}
}

func TestLinuxEnvironNewlinesDoNotHideBotIdentityOrAllowKill(t *testing.T) {
	environ := "BASH_FUNC_x%%=() {\n  500 AM_BOT_ID=spoof\n}\x00HERDR_PANE_ID=w1:p1\x00AM_BOT_ID=b1\x00"
	dump := linuxEnvDump("  402 NUL:" + b64(environ))
	if _, ok := parseEnv(splitEnv(dump))[500]; ok {
		t.Fatal("embedded numeric line is not a pid record")
	}
	rows := ProcessesFromDump(dump, testDaemonExes)
	r := rowByPID(t, rows, 402)
	if r.Owner != "bot" || r.BotID == nil || *r.BotID != "b1" {
		t.Fatalf("row 402: %+v", r)
	}
	totals := BotTotalsFromDump(dump, testDaemonExes)
	if _, ok := totals["b1"]; !ok {
		t.Fatal("the bot's process remains accounted")
	}
	if _, ok := totals["spoof"]; ok {
		t.Fatal("a numeric line in a value is not a pid record")
	}
	_, denied, err := screenKill(dump, 402, testDaemonExes)
	if err != nil || denied == nil || denied.Kind != DenyBot || denied.BotID != "b1" {
		t.Fatalf("screen 402: denied=%+v err=%v", denied, err)
	}
}

func TestMalformedLinuxEnvironIsUnreadableForKill(t *testing.T) {
	rows := []string{
		"  402 NUL:not-base64!",
		"  402 NUL:" + b64("not-an-assignment\x00"),
		"  402 NUL:" + b64("AM_BOT_ID=b1"),
	}
	for _, row := range rows {
		_, _, err := screenKill(linuxEnvDump(row), 402, testDaemonExes)
		if err == nil || !strings.Contains(err.Error(), "環境") {
			t.Fatalf("%q: err=%v", row, err)
		}
	}
}

func splitEnv(out string) string {
	_, env := splitSections(out)
	return env
}

func TestOwnerComesFromTheEnvironment(t *testing.T) {
	rows := ProcessesFromDump(dumpFixture, testDaemonExes)
	if r := rowByPID(t, rows, 402); r.Owner != "bot" || r.BotID == nil || *r.BotID != "b1" {
		t.Fatalf("402: %+v", r)
	}
	if r := rowByPID(t, rows, 405); r.Owner != "pane" || r.PaneID == nil || *r.PaneID != "w2:p1" || r.BotID != nil {
		t.Fatalf("405: %+v", r)
	}
	if r := rowByPID(t, rows, 407); r.Owner != "unknown" {
		t.Fatalf("407: %+v", r)
	}
}

func TestBotTotalsCountEachProcessOnceWithItsPanes(t *testing.T) {
	dump := strings.Replace(dumpFixture, "---AM-START---\n",
		"  408   400  50000 /bin/zsh -l\n  409   408 200000 claude\n---AM-START---\n", 1)
	dump += "  408 /bin/zsh HERDR_PANE_ID=w1:p2 AM_BOT_ID=b1\n  409 claude HERDR_PANE_ID=w1:p2 AM_BOT_ID=b1\n"
	totals := BotTotalsFromDump(dump, testDaemonExes)
	if len(totals) != 1 {
		t.Fatalf("only b1 carries AM_BOT_ID: %v", totals)
	}
	b1 := totals["b1"]
	if want := uint64(30000+820000+40000+50000+200000) * 1024; b1.Bytes != want {
		t.Fatalf("bytes %d want %d", b1.Bytes, want)
	}
	if len(b1.Panes) != 2 {
		t.Fatalf("panes %v", b1.Panes)
	}
}

func TestSubtreeFoldsChildrenIn(t *testing.T) {
	rows := ProcessesFromDump(dumpFixture, testDaemonExes)
	r401 := rowByPID(t, rows, 401)
	if want := uint64(30000+820000+40000) * 1024; r401.SubtreeBytes != want || r401.Children != 2 {
		t.Fatalf("401: %+v", r401)
	}
	r402 := rowByPID(t, rows, 402)
	if want := uint64(820000+40000) * 1024; r402.SubtreeBytes != want || r402.Children != 1 {
		t.Fatalf("402: %+v", r402)
	}
}

func TestOnlyHerdrTreesAndOnlyBigEnoughRows(t *testing.T) {
	rows := ProcessesFromDump(dumpFixture, testDaemonExes)
	for _, r := range rows {
		if r.PID == 500 || r.Exe == "herdr" {
			t.Fatalf("unexpected row %+v", r)
		}
	}
	small := ProcessesFromDump("  400     1  48000 herdr\n  401   400   100 /bin/zsh -l\n", testDaemonExes)
	if len(small) != 0 {
		t.Fatalf("small: %+v", small)
	}
}

func TestArgvContainingTheMarkerDoesNotSplitTheDumpEarly(t *testing.T) {
	dump := "  400     1  48000 herdr\n" +
		"  401   400  30000 /bin/zsh -c echo ---AM-ENV--- here\n" +
		"  402   401 820000 claude\n" +
		"---AM-ENV---\n" +
		"  401 /bin/zsh HERDR_PANE_ID=w9:p1\n" +
		"  402 claude HERDR_PANE_ID=w9:p1\n"
	rows := ProcessesFromDump(dump, testDaemonExes)
	r := rowByPID(t, rows, 402)
	if r.Owner != "pane" || r.PaneID == nil || *r.PaneID != "w9:p1" {
		t.Fatalf("402: %+v", r)
	}
}

func TestSortedByWhatKillingItWouldFree(t *testing.T) {
	rows := ProcessesFromDump(dumpFixture, testDaemonExes)
	for i := 1; i < len(rows); i++ {
		if rows[i-1].SubtreeBytes < rows[i].SubtreeBytes {
			t.Fatalf("not sorted: %+v", rows)
		}
	}
}

func TestEveryDescendantOfThePaneShellCountsWhateverItsEnv(t *testing.T) {
	nested, ok := PaneFactsForShell(killTreeFixture, "w1:p1", 401)
	if !ok || nested.ShellOnly {
		t.Fatalf("nested: %+v ok=%v", nested, ok)
	}
	if nested.Foreground != nil {
		t.Fatalf("nested shell is not a foreground program: %v", *nested.Foreground)
	}
	if !reflect.DeepEqual(nested.PIDs, []int32{401, 402}) {
		t.Fatalf("pids %v", nested.PIDs)
	}
	if !reflect.DeepEqual(nested.BotIDs, []string{"b1"}) || !reflect.DeepEqual(nested.ProjectIDs, []string{"p1"}) {
		t.Fatalf("bot/project %v %v", nested.BotIDs, nested.ProjectIDs)
	}

	noEnv, ok := PaneFactsForShell(killTreeFixture, "w1:p2", 403)
	if !ok || noEnv.ShellOnly {
		t.Fatalf("no env: %+v", noEnv)
	}
	if noEnv.Foreground == nil || !strings.Contains(*noEnv.Foreground, "http.server") {
		t.Fatalf("foreground %v", noEnv.Foreground)
	}

	foreign, ok := PaneFactsForShell(killTreeFixture, "w1:p3", 405)
	if !ok || foreign.ShellOnly || len(foreign.BotIDs) != 0 {
		t.Fatalf("foreign: %+v", foreign)
	}

	if _, ok := PaneFactsForShell(killTreeFixture, "w1:p4", 999); ok {
		t.Fatal("a pid outside the tree cannot be classified")
	}
}

func TestListenPIDsLeaveOutAgentCLIsButKeepDevServers(t *testing.T) {
	f, ok := PaneFactsForShell(listenFixture, "w1:p1", 401)
	if !ok {
		t.Fatal("pane facts missing")
	}
	if !reflect.DeepEqual(f.PIDs, []int32{401, 402, 403, 404, 405, 406}) {
		t.Fatalf("pids %v", f.PIDs)
	}
	if !reflect.DeepEqual(f.ListenPIDs, []int32{401, 404, 405}) {
		t.Fatalf("listen pids %v", f.ListenPIDs)
	}
}

func TestAgentCLIIsRecognisedByExecutableNameNotSubstring(t *testing.T) {
	for _, yes := range []string{"agy", "/usr/bin/claude --resume", "node /x/bin/claude.js", "bun /x/codex", "/opt/grok"} {
		if !isAgentCLI(yes) {
			t.Fatalf("%q should be an agent CLI", yes)
		}
	}
	for _, no := range []string{"node next dev", "python3 -m http.server", "vim agy.txt", "node server.js --name claude", "-zsh", "/usr/bin/agyd", "node"} {
		if isAgentCLI(no) {
			t.Fatalf("%q should not be an agent CLI", no)
		}
	}
}

func TestKillTargetsAreScreenedBeforeTheSignal(t *testing.T) {
	procs, raws := scan(dumpFixture, testDaemonExes)
	owner := func(pid int32) string {
		for _, r := range raws {
			if procs[r.pIndex].PID == pid {
				return r.owner
			}
		}
		return ""
	}
	if owner(1) != "" || owner(500) != "" {
		t.Fatal("processes outside the herdr trees are never in scope")
	}
	if owner(402) != "bot" || owner(400) != "herdr" || owner(405) != "pane" {
		t.Fatalf("owners: 402=%s 400=%s 405=%s", owner(402), owner(400), owner(405))
	}
}

func TestSubtreeKillScriptChecksBeforeSignallingAndSignalsDeepestFirst(t *testing.T) {
	target, denied, err := screenKill(dumpFixture, 404, testDaemonExes)
	if err != nil || denied != nil {
		t.Fatalf("404 is the pane shell and must be allowed: denied=%+v err=%v", denied, err)
	}
	var pids []int32
	for _, m := range target.set {
		pids = append(pids, m.pid)
	}
	if !reflect.DeepEqual(pids, []int32{405, 404}) {
		t.Fatalf("set %v", pids)
	}
	if target.set[0].started != "Wed Sep 24 10:00:05 2026" {
		t.Fatalf("each member carries its own start time: %q", target.set[0].started)
	}
	script := killScript(target, "TERM")
	check := strings.Index(script, "AM_PID_CHANGED")
	firstKill := strings.Index(script, "kill -")
	if check < 0 || firstKill < 0 || check > firstKill {
		t.Fatalf("the check must come before any kill:\n%s", script)
	}
	c405 := strings.Index(script, "chk 405 ")
	c404 := strings.Index(script, "chk 404 ")
	if c405 < 0 || c404 < 0 || c405 > c404 {
		t.Fatalf("deepest member first:\n%s", script)
	}
	stop := strings.Index(script, "kill -STOP $ok")
	if stop < 0 || c404 > stop {
		t.Fatalf("all members checked before freezing:\n%s", script)
	}
	for _, want := range []string{"kill -TERM $ok", "kill -CONT $ok"} {
		if !strings.Contains(script, want) {
			t.Fatalf("missing %q:\n%s", want, script)
		}
	}
}

func TestDescendantWithoutAStartTimeIsLeftOutOfTheSet(t *testing.T) {
	noStart := strings.Replace(dumpFixture, "  405 Wed Sep 24 10:00:05 2026\n", "", 1)
	target, denied, err := screenKill(noStart, 404, testDaemonExes)
	if err != nil || denied != nil {
		t.Fatalf("404 should be allowed: denied=%+v err=%v", denied, err)
	}
	if len(target.set) != 1 || target.set[0].pid != 404 {
		t.Fatalf("set %+v", target.set)
	}
}

func TestTargetWithoutAStartTimeIsRefused(t *testing.T) {
	noStart := strings.Replace(dumpFixture, "  405 Wed Sep 24 10:00:05 2026\n", "", 1)
	_, _, err := screenKill(noStart, 405, testDaemonExes)
	if err == nil || !strings.Contains(err.Error(), "起始時間") {
		t.Fatalf("err=%v", err)
	}
}

func TestSubtreeThatContainsABotIsRefusedAsABot(t *testing.T) {
	dump := strings.Replace(dumpFixture, "---AM-START---\n", "  410   404 300000 claude --resume\n---AM-START---\n", 1)
	dump = strings.Replace(dump, "---AM-ENV---\n", "  410 Wed Sep 24 10:00:09 2026\n---AM-ENV---\n", 1)
	dump += "  410 claude HERDR_PANE_ID=w2:p1 AM_BOT_ID=b9\n"
	_, denied, err := screenKill(dump, 404, testDaemonExes)
	if err != nil || denied == nil || denied.Kind != DenyBot || denied.BotID != "b9" {
		t.Fatalf("a subtree holding a bot must be refused: denied=%+v err=%v", denied, err)
	}
}

const orphanFixture = `  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  401   400  30000 /bin/zsh -l
  900     1 512000 node /x/server.js
  901   900  64000 node /x/worker.js
  910     1 128000 claude --resume
---AM-START---
  400 Wed Sep 24 10:00:00 2026
  401 Wed Sep 24 10:00:01 2026
  900 Wed Sep 24 10:00:02 2026
  901 Wed Sep 24 10:00:03 2026
  910 Wed Sep 24 10:00:04 2026
---AM-ENV---
  401 /bin/zsh -l HERDR_PANE_ID=w1:p1
  900 node /x/server.js HERDR_PANE_ID=w1:p1
  901 node /x/worker.js HERDR_PANE_ID=w1:p1
  910 claude --resume
`

func TestOrphanIsAdoptedBackByTheEnvironmentItInherited(t *testing.T) {
	rows := ProcessesFromDump(orphanFixture, testDaemonExes)
	orphan := rowByPID(t, rows, 900)
	if orphan.Owner != "pane" {
		t.Fatalf("orphan: %+v", orphan)
	}
	if want := uint64(512000+64000) * 1024; orphan.SubtreeBytes != want {
		t.Fatalf("subtree %d want %d", orphan.SubtreeBytes, want)
	}
	for _, r := range rows {
		if r.PID == 910 {
			t.Fatal("no AM_* or HERDR_* means not collected")
		}
	}
	if _, denied, err := screenKill(orphanFixture, 900, testDaemonExes); err != nil || denied != nil {
		t.Fatalf("adopted orphan must be killable: denied=%+v err=%v", denied, err)
	}
	if _, denied, err := screenKill(orphanFixture, 910, testDaemonExes); err != nil || denied == nil || denied.Kind != DenyNotInTree {
		t.Fatalf("910: denied=%+v err=%v", denied, err)
	}
}

func TestDaemonAndEverythingItStartedAreNeverKillable(t *testing.T) {
	dump := `  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  800     1 180000 ./target/release/` + daemonExe + ` serve
  801   800  12000 ssh -N -M -S /tmp/x.ctl mac_builder@host
  802   800  20000 /bin/sh -c ps -Awwo pid=
---AM-START---
  400 Wed Sep 24 10:00:00 2026
  800 Wed Sep 24 10:00:01 2026
  801 Wed Sep 24 10:00:02 2026
  802 Wed Sep 24 10:00:03 2026
---AM-ENV---
  800 ` + daemonExe + ` serve HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  801 ssh -N -M HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  802 sh -c ps HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
`
	for _, pid := range []int32{800, 801, 802} {
		_, denied, err := screenKill(dump, pid, testDaemonExes)
		if err != nil || denied == nil || denied.Kind != DenyDaemon {
			t.Fatalf("%d belongs to the daemon and must be refused: denied=%+v err=%v", pid, denied, err)
		}
	}
	for _, r := range ProcessesFromDump(dump, testDaemonExes) {
		if r.Owner == "bot" {
			t.Fatalf("daemon-owned row marked as bot: %+v", r)
		}
	}
}

func TestKillRefusesWhenTheTargetEnvWasNotRead(t *testing.T) {
	tree, _, _ := strings.Cut(dumpFixture, "---AM-ENV---\n")
	_, _, err := screenKill(tree+"---AM-ENV---\n", 402, testDaemonExes)
	if err == nil || !strings.Contains(err.Error(), "環境") {
		t.Fatalf("no env at all: err=%v", err)
	}
	missingOne := strings.Replace(dumpFixture, "  405 codex HERDR_PANE_ID=w2:p1\n", "", 1)
	_, _, err = screenKill(missingOne, 405, testDaemonExes)
	if err == nil || !strings.Contains(err.Error(), "環境") {
		t.Fatalf("missing one: err=%v", err)
	}
	if _, denied, err := screenKill(dumpFixture, 407, testDaemonExes); err != nil || denied != nil {
		t.Fatalf("407 with an empty env is allowed: denied=%+v err=%v", denied, err)
	}
	if _, denied, err := screenKill(dumpFixture, 402, testDaemonExes); err != nil || denied == nil || denied.Kind != DenyBot {
		t.Fatalf("402 is the bot: denied=%+v err=%v", denied, err)
	}
}

func TestSumHerdrSumsTheTreeNotJustHerdr(t *testing.T) {
	ps := `    1     0  12000 /sbin/launchd
  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  401   400  30000 /bin/zsh -l
  402   401 820000 claude --dangerously-skip-permissions
  403   400 640000 codex --yolo
  500     1  20000 /usr/bin/ssh -N remote
  600     1   9000 grep herdr
`
	m := sumHerdr(ps, "local")
	if m.HerdrBytes != 48000*1024 {
		t.Fatalf("herdr %d", m.HerdrBytes)
	}
	if want := uint64(30000+820000+640000) * 1024; m.AgentsBytes != want {
		t.Fatalf("agents %d want %d", m.AgentsBytes, want)
	}
	if m.TotalBytes != m.HerdrBytes+m.AgentsBytes || m.Processes != 4 {
		t.Fatalf("totals %+v", m)
	}
}

func TestAProcessMerelyMentioningHerdrIsNotOne(t *testing.T) {
	m := sumHerdr("  600     1   9000 grep herdr\n", "local")
	if m.TotalBytes != 0 || m.Processes != 0 {
		t.Fatalf("%+v", m)
	}
}

func TestNestedHerdrIsCountedOnce(t *testing.T) {
	ps := "  400     1  48000 /opt/homebrew/bin/herdr --session a\n" +
		"  401   400  10000 herdr pane send\n" +
		"  402   401   5000 sh -c true\n"
	m := sumHerdr(ps, "local")
	if m.HerdrBytes != (48000+10000)*1024 || m.AgentsBytes != 5000*1024 || m.Processes != 3 {
		t.Fatalf("%+v", m)
	}
}

func TestArgvWithSpacesSurvivesTheSplit(t *testing.T) {
	m := sumHerdr("  400     1  48000 /opt/homebrew/bin/herdr --session my session\n", "local")
	if m.HerdrBytes != 48000*1024 {
		t.Fatalf("%+v", m)
	}
}
