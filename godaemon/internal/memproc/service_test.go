package memproc

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const testHost = "local"

type fakeBots map[string]BotRef

func (f fakeBots) BotRef(_ context.Context, id string) (BotRef, bool, error) {
	r, ok := f[id]
	return r, ok, nil
}

type fakeHosts []HostEntry

func (f fakeHosts) Hosts(context.Context) []HostEntry { return f }

type rig struct {
	log     *portstest.CallLog
	runtime *portstest.FakeHostRuntime
	exec    *portstest.FakeHostExecPort
	probe   *portstest.FakePaneProbe
}

func newRig(t *testing.T) rig {
	t.Helper()
	log := portstest.NewCallLog()
	r := rig{
		log:     log,
		runtime: portstest.NewFakeHostRuntime(log),
		exec:    portstest.NewFakeHostExecPort(log),
		probe:   portstest.NewFakePaneProbe(),
	}
	r.runtime.SetFence(testHost, ports.HostFence{HostID: testHost, Generation: 7})
	return r
}

func (r rig) service(bots fakeBots, hosts fakeHosts) *Service {
	return &Service{
		Hosts:      hosts,
		Runtime:    r.runtime,
		Exec:       r.exec,
		Probe:      r.probe,
		Bots:       bots,
		DaemonExes: testDaemonExes,
		Emit:       func(context.Context, MemSnapshot) {},
	}
}

func hostExecCalls(log *portstest.CallLog) int {
	n := 0
	for _, e := range log.Snapshot() {
		if e.Port == "host_exec" && e.Method == "exec" {
			n++
		}
	}
	return n
}

func TestLiveDumpRunsThePSTreeThroughHostExec(t *testing.T) {
	r := newRig(t)
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec}
	r.exec.SetExecResult(psTreeEnv, ports.ExecResult{Stdout: dumpFixture})
	got, err := live.Dump(context.Background(), testHost)
	if err != nil || got != dumpFixture {
		t.Fatalf("dump %q err=%v", got, err)
	}
	if live.PortMode() != ports.ModeLive {
		t.Fatal("live probe must declare ModeLive")
	}
}

func TestLiveDumpRefusesADisconnectedHost(t *testing.T) {
	r := newRig(t)
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec}
	if _, err := live.Dump(context.Background(), "mac_builder"); err == nil {
		t.Fatal("no fence means not connected")
	}
	if hostExecCalls(r.log) != 0 {
		t.Fatal("nothing may be executed on an unconnected host")
	}
}

func TestLiveDumpReportsAFailingPS(t *testing.T) {
	r := newRig(t)
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec}
	r.exec.SetExecResult(psTreeEnv, ports.ExecResult{ExitCode: 1})
	if _, err := live.Dump(context.Background(), testHost); err == nil || !strings.Contains(err.Error(), "ps exited 1") {
		t.Fatalf("err=%v", err)
	}
}

func TestListenPortsReadsLsofOnlyOnLocal(t *testing.T) {
	r := newRig(t)
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec}
	lsofOut := "p4201\nn127.0.0.1:3010\nn*:8000\np4202\nn[::1]:3010\n"
	r.exec.SetExecResult(lsofListenCmd+"4201,4202", ports.ExecResult{Stdout: lsofOut})
	got, readable, err := live.ListenPorts(context.Background(), testHost, []int32{4201, 4202})
	if err != nil || !readable || !reflect.DeepEqual(got, []uint16{3010, 8000}) {
		t.Fatalf("ports %v readable=%v err=%v", got, readable, err)
	}
	remote, readable, err := live.ListenPorts(context.Background(), "mac_builder", []int32{4201})
	if err != nil || !readable || len(remote) != 0 {
		t.Fatalf("remote must skip the round trip: %v %v %v", remote, readable, err)
	}
}

func TestListenPortsReadsLsofOutputEvenWhenLsofExitsOne(t *testing.T) {
	r := newRig(t)
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec}
	r.exec.SetExecResult(lsofListenCmd+"77", ports.ExecResult{ExitCode: 1, Stdout: "p77\nn*:9000\n"})
	got, readable, err := live.ListenPorts(context.Background(), testHost, []int32{77})
	if err != nil || !readable || len(got) != 1 || got[0] != 9000 {
		t.Fatalf("ports %v readable=%v err=%v; a pid that exited mid-scan must not blank the read", got, readable, err)
	}
}

func TestListenPortsDoesNotLookAtLsofExitCodeLikeRust(t *testing.T) {
	r := newRig(t)
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec}
	r.exec.SetExecResult(lsofListenCmd+"77", ports.ExecResult{ExitCode: 2, Stderr: "boom"})
	got, readable, err := live.ListenPorts(context.Background(), testHost, []int32{77})
	if err != nil || !readable || len(got) != 0 {
		t.Fatalf("ports %v readable=%v err=%v; Rust reads stdout only", got, readable, err)
	}
}

func TestListenPortsEmptyLsofIsReadableAndEmpty(t *testing.T) {
	r := newRig(t)
	live := &LivePaneProbe{Runtime: r.runtime, Exec: r.exec}
	r.exec.SetExecResult(lsofListenCmd+"77", ports.ExecResult{ExitCode: 1})
	got, readable, err := live.ListenPorts(context.Background(), testHost, []int32{77})
	if err != nil || !readable || len(got) != 0 {
		t.Fatalf("ports %v readable=%v err=%v", got, readable, err)
	}
}

func TestParseLsofKeepsPortsPerPIDSortedAndUnique(t *testing.T) {
	got := parseLsof("p10\nn*:9000\nn127.0.0.1:80\nn127.0.0.1:80\np11\nn[::1]:443\nqjunk\nnnoport\n")
	want := map[int32][]uint16{10: {80, 9000}, 11: {443}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
}

func TestServiceProcessesNamesTheBots(t *testing.T) {
	r := newRig(t)
	r.probe.SetDump(testHost, dumpFixture)
	svc := r.service(fakeBots{"b1": {Name: "worker", ProjectID: "proj-1"}}, nil)
	got, err := svc.Processes(context.Background(), testHost)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != testHost || got.SampledAt == "" {
		t.Fatalf("envelope %+v", got)
	}
	row := rowByPID(t, got.Processes, 402)
	if row.BotName == nil || *row.BotName != "worker" || row.ProjectID == nil || *row.ProjectID != "proj-1" {
		t.Fatalf("bot 402: %+v", row)
	}
}

func TestServiceKillDeniesABotBeforeAnyExec(t *testing.T) {
	r := newRig(t)
	r.probe.SetDump(testHost, dumpFixture)
	svc := r.service(nil, nil)
	res, denied, err := svc.Kill(context.Background(), testHost, 402, "TERM")
	if err != nil || res != nil || denied == nil || denied.Kind != DenyBot {
		t.Fatalf("res=%+v denied=%+v err=%v", res, denied, err)
	}
	if hostExecCalls(r.log) != 0 {
		t.Fatal("a refused target must never reach the host")
	}
}

func TestServiceKillRunsTheScreenedScriptAndReportsWhatWasSent(t *testing.T) {
	r := newRig(t)
	r.probe.SetDump(testHost, dumpFixture)
	target, _, err := screenKill(dumpFixture, 404, testDaemonExes)
	if err != nil {
		t.Fatal(err)
	}
	var emitted []MemSnapshot
	svc := r.service(nil, nil)
	svc.Emit = func(_ context.Context, s MemSnapshot) { emitted = append(emitted, s) }
	r.exec.SetExecResult(killScript(target, "TERM"), ports.ExecResult{Stdout: "AM_KILLED 404\n"})
	res, denied, err := svc.Kill(context.Background(), testHost, 404, "")
	if err != nil || denied != nil {
		t.Fatalf("denied=%+v err=%v", denied, err)
	}
	if res.PID != 404 || res.Signal != "TERM" || res.Exe != "zsh" || res.Host != testHost {
		t.Fatalf("exe/host %+v", res)
	}
	if !reflect.DeepEqual(res.Skipped, []int32{405}) {
		t.Fatalf("skipped %v", res.Skipped)
	}
	if len(emitted) != 1 {
		t.Fatalf("mem_updated must be emitted once, got %d", len(emitted))
	}
}

func TestServiceKillReportsAPIDThatChangedAsDenied(t *testing.T) {
	r := newRig(t)
	r.probe.SetDump(testHost, dumpFixture)
	target, _, _ := screenKill(dumpFixture, 404, testDaemonExes)
	r.exec.SetExecResult(killScript(target, "TERM"), ports.ExecResult{Stdout: "AM_PID_CHANGED\n"})
	svc := r.service(nil, nil)
	res, denied, err := svc.Kill(context.Background(), testHost, 404, "TERM")
	if err != nil || res != nil || denied == nil || denied.Kind != DenyPIDChanged {
		t.Fatalf("res=%+v denied=%+v err=%v", res, denied, err)
	}
}

func TestServiceSampleReportsUnconnectedHostAndSumsTheRest(t *testing.T) {
	r := newRig(t)
	r.exec.SetExecResult(sampleCmd(), ports.ExecResult{Stdout: machineMark + "\nMemTotal:       1048576 kB\nMemAvailable:    524288 kB\n" + psMark + "\n" + "  400     1  48000 herdr --session x\n  401   400  30000 claude\n"})
	r.probe.SetDump(testHost, "")
	svc := r.service(nil, fakeHosts{{Name: testHost, Connected: true}, {Name: "mac_builder", Connected: false}})
	snap := svc.Sample(context.Background())
	if len(snap.Hosts) != 2 {
		t.Fatalf("hosts %+v", snap.Hosts)
	}
	local := snap.Hosts[0]
	if local.Error != nil || local.HerdrBytes != 48000*1024 || local.AgentsBytes != 30000*1024 || local.Machine == nil {
		t.Fatalf("local %+v", local)
	}
	remote := snap.Hosts[1]
	if remote.Error == nil || *remote.Error != "未連線" || remote.Browsers == nil {
		t.Fatalf("remote %+v", remote)
	}
	if snap.TotalBytes != local.TotalBytes || snap.Processes != local.Processes {
		t.Fatalf("snapshot sums %+v", snap)
	}
}

func TestServiceSampleAttributesBotMemoryToItsProject(t *testing.T) {
	r := newRig(t)
	r.exec.SetExecResult(sampleCmd(), ports.ExecResult{Stdout: "  400     1  48000 herdr\n"})
	r.probe.SetDump(testHost, dumpFixture)
	svc := r.service(fakeBots{"b1": {Name: "worker", ProjectID: "proj-1"}, "gone": {Name: "x", ProjectID: "proj-2", Deleted: true}}, fakeHosts{{Name: testHost, Connected: true}})
	snap := svc.Sample(context.Background())
	if len(snap.Projects) != 1 {
		t.Fatalf("projects %+v", snap.Projects)
	}
	p := snap.Projects[0]
	if p.ProjectID != "proj-1" || p.Host != testHost || p.Panes != 1 || p.Bytes != uint64(30000+820000+40000)*1024 {
		t.Fatalf("project %+v", p)
	}
}

func TestSnapshotChangeDetectionIgnoresKiBJitter(t *testing.T) {
	base := MemSnapshot{TotalBytes: 100 << 20, Hosts: []HostMem{{Host: "local", Browsers: []BrowserMem{}}}}
	jitter := base
	jitter.TotalBytes += 512 << 10
	if snapshotChanged(base, jitter) {
		t.Fatal("sub-MiB drift must not be pushed")
	}
	moved := base
	moved.TotalBytes += 2 << 20
	if !snapshotChanged(base, moved) {
		t.Fatal("a MiB-scale move must be pushed")
	}
}

type failingBots struct{}

func (failingBots) BotRef(context.Context, string) (BotRef, bool, error) {
	return BotRef{}, false, errors.New("db down")
}

func TestBotLookupFailureStillReturnsTheRows(t *testing.T) {
	r := newRig(t)
	r.probe.SetDump(testHost, dumpFixture)
	svc := r.service(nil, nil)
	svc.Bots = failingBots{}
	got, err := svc.Processes(context.Background(), testHost)
	if err != nil {
		t.Fatalf("a failed bot lookup must not fail the request: %v", err)
	}
	row := rowByPID(t, got.Processes, 402)
	if row.BotName != nil || row.ProjectID != nil || row.BotID == nil || *row.BotID != "b1" {
		t.Fatalf("row 402: %+v", row)
	}
}

func TestKillRefusesBeforeAnySignalWhenEmitIsNotWired(t *testing.T) {
	r := newRig(t)
	r.probe.SetDump(testHost, killTreeFixture)
	svc := r.service(nil, nil)
	svc.Emit = nil
	res, denied, err := svc.Kill(context.Background(), testHost, 404, "TERM")
	if err == nil || res != nil || denied != nil {
		t.Fatalf("res=%+v denied=%+v err=%v", res, denied, err)
	}
	if hostExecCalls(r.log) != 0 {
		t.Fatal("no signal may be sent when mem_updated cannot be emitted")
	}
}

func TestBaseProtectionKeepsTheRustDaemonRefusedWithoutExtraNames(t *testing.T) {
	dump := "  400     1  48000 /opt/homebrew/bin/herdr --session a\n" +
		"  800   400 180000 ./target/release/agents-managerd serve\n" +
		"  801   800  12000 ssh -N host\n" +
		"---AM-START---\n" +
		"  400 Wed Sep 24 10:00:00 2026\n  800 Wed Sep 24 10:00:01 2026\n  801 Wed Sep 24 10:00:02 2026\n" +
		"---AM-ENV---\n" +
		"  800 agents-managerd serve HERDR_PANE_ID=w1:p1\n" +
		"  801 ssh -N host HERDR_PANE_ID=w1:p1\n"
	r := newRig(t)
	r.probe.SetDump(testHost, dump)
	svc := r.service(nil, nil)
	svc.DaemonExes = nil
	_, denied, err := svc.Kill(context.Background(), testHost, 801, "TERM")
	if err != nil || denied == nil || denied.Kind != DenyDaemon {
		t.Fatalf("denied=%+v err=%v", denied, err)
	}
}

func TestKillSignalIsASCIIOnlyLikeRust(t *testing.T) {
	r := newRig(t)
	r.probe.SetDump(testHost, dumpFixture)
	target, _, _ := screenKill(dumpFixture, 404, testDaemonExes)
	r.exec.SetExecResult(killScript(target, "TERM"), ports.ExecResult{Stdout: "AM_KILLED 404 405\n"})
	svc := r.service(nil, nil)
	res, denied, err := svc.Kill(context.Background(), testHost, 404, "K\u212aILL")
	if err != nil || denied != nil || res.Signal != "TERM" {
		t.Fatalf("res=%+v denied=%+v err=%v", res, denied, err)
	}
}

func TestBase64PaddingBitsMustBeCanonicalLikeRust(t *testing.T) {
	_, _, err := screenKill(linuxEnvDump("  402 NUL:QR=="), 402, testDaemonExes)
	if err == nil || !strings.Contains(err.Error(), "環境") {
		t.Fatalf("non-canonical padding must leave the env unreadable: %v", err)
	}
}

func TestCPUPercentProjectsThroughF32AsRust(t *testing.T) {
	v := float32(33.33)
	b, err := json.Marshal(projectCPU(&v))
	if err != nil || string(b) != "33.33000183105469" {
		t.Fatalf("got %s err=%v", b, err)
	}
}
