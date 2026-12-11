package buildcounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var bg = context.Background()

func parse(t *testing.T, raw string) Build {
	t.Helper()
	b, err := ParseBuild([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func twoRemoteHosts(t *testing.T, first, second string) Build {
	return parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \""+first+"\"\n[[build.remote.hosts]]\nhost = \""+second+"\"\nuser = \"me\"\n")
}

func newSnap(t *testing.T, cfg Build, probe Probe) *Snapshotter {
	t.Helper()
	cacheMu.Lock()
	cache = map[string]cached{}
	cacheMu.Unlock()
	store, _ := testdb.ShadowStore(t, "")
	return &Snapshotter{Store: store, Lock: &sync.Mutex{}, Config: func() Build { return cfg }, DataDir: t.TempDir(), Home: t.TempDir(), HasHome: true, Probe: probe}
}

func slot(t *testing.T, s *Snapshotter, holder, status string) {
	t.Helper()
	var expires any
	if status == "held" {
		expires = db.IsoIn(300)
	}
	if err := s.Store.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, "INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at) VALUES (?, 'tok', NULL, 'test', 'local', ?, ?, ?, ?)",
			holder, status, db.Now(), db.Now(), expires)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func snapshot(t *testing.T, s *Snapshotter) map[string]any {
	t.Helper()
	v, err := s.Snapshot(bg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func host(v map[string]any, i int) map[string]any {
	return v["remote"].(map[string]any)["hosts"].([]any)[i].(map[string]any)
}

func TestTotalsAddLocalSlotsAndEveryRemoteHost(t *testing.T) {
	s := newSnap(t, twoRemoteHosts(t, "sum-a", "sum-b"), func(h remotecargo.BuildTarget, _ string) (uint64, uint64, error) {
		if h.Host() == "sum-a" {
			return 2, 1, nil
		}
		return 1, 0, nil
	})
	slot(t, s, "h1", "held")
	slot(t, s, "h2", "waiting")
	v := snapshot(t, s)
	if host(v, 0)["active"] != 2.0 || host(v, 0)["waiting"] != 1.0 || host(v, 1)["active"] != 1.0 {
		t.Fatal(v["remote"])
	}
	if v["total_active"] != 4.0 || v["total_waiting"] != 2.0 {
		t.Fatal(v["total_active"], v["total_waiting"])
	}
	if runs, ok := v["remote_runs"].([]any); !ok || len(runs) != 0 {
		t.Fatalf("remote_runs is an empty list, not null: %#v", v["remote_runs"])
	}
}

func TestAnUnreadableRemoteHostIsNullAndDoesNotBlock(t *testing.T) {
	s := newSnap(t, twoRemoteHosts(t, "bad-a", "bad-b"), func(h remotecargo.BuildTarget, _ string) (uint64, uint64, error) {
		if h.Host() == "bad-a" {
			return 0, 0, errors.New("ssh 回 255")
		}
		time.Sleep(3 * time.Second)
		return 9, 9, nil
	})
	slot(t, s, "h1", "held")
	t0 := time.Now()
	v := snapshot(t, s)
	if el := time.Since(t0); el >= 5*time.Second {
		t.Fatalf("卡住的那台不能擋回應：%v", el)
	}
	for i := range 2 {
		if a, ok := host(v, i)["active"]; !ok || a != nil {
			t.Fatal(i, host(v, i))
		}
		if w, ok := host(v, i)["waiting"]; !ok || w != nil {
			t.Fatal(i, host(v, i))
		}
	}
	if v["total_active"] != 1.0 || v["total_waiting"] != 0.0 {
		t.Fatal(v["total_active"], v["total_waiting"])
	}
}

func TestTheSameMachinePoolDoesNotDoubleCountLocalCargo(t *testing.T) {
	cfg := parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"127.0.0.1\"\nremote_root = \"dedup-root\"\n")
	s := newSnap(t, cfg, func(remotecargo.BuildTarget, string) (uint64, uint64, error) { return 3, 0, nil })
	slot(t, s, "h1", "held")
	v := snapshot(t, s)
	if host(v, 0)["active"] != 2.0 || v["total_active"] != 3.0 {
		t.Fatal(host(v, 0), v["total_active"])
	}
}

func TestOnlyTheFirstSameMachineTargetSharesTheLocalPool(t *testing.T) {
	cfg := parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"127.0.0.1\"\nremote_root = \"pool-once\"\n[[build.remote.hosts]]\nhost = \"localhost\"\nuser = \"me\"\nremote_root = \"pool-twice\"\n")
	s := newSnap(t, cfg, func(remotecargo.BuildTarget, string) (uint64, uint64, error) { return 3, 0, nil })
	slot(t, s, "h1", "held")
	v := snapshot(t, s)
	if host(v, 0)["active"] != 2.0 || host(v, 1)["active"] != 3.0 || v["total_active"] != 6.0 {
		t.Fatal(host(v, 0), host(v, 1), v["total_active"])
	}
}

func TestWithoutHomeOrWithAPoolMaxOfZeroNothingIsDeducted(t *testing.T) {
	cfg := parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"localhost\"\nremote_root = \"no-home\"\n")
	s := newSnap(t, cfg, func(remotecargo.BuildTarget, string) (uint64, uint64, error) { return 3, 0, nil })
	s.Home, s.HasHome = "", false
	slot(t, s, "h1", "held")
	if v := snapshot(t, s); host(v, 0)["active"] != 3.0 || v["total_active"] != 4.0 {
		t.Fatal(host(v, 0), v["total_active"])
	}
}

func TestAnEmptyHomeStillDeductsTheSameMachinePoolLikeRustVarOs(t *testing.T) {
	cfg := parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"localhost\"\nremote_root = \"/srv/empty-home\"\n")
	s := newSnap(t, cfg, func(remotecargo.BuildTarget, string) (uint64, uint64, error) { return 3, 0, nil })
	s.Home, s.HasHome = "", true
	slot(t, s, "h1", "held")
	if v := snapshot(t, s); host(v, 0)["active"] != 2.0 || v["total_active"] != 3.0 {
		t.Fatal("var_os gives Some(\"\") and same_machine_slot_pool does not look at home", host(v, 0), v["total_active"])
	}
}

func TestARemoteHostIsNeverDeductedEvenIfItCountsFewerThanTheLocalSlots(t *testing.T) {
	cfg := parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"127.0.0.1\"\nremote_root = \"saturate\"\n")
	s := newSnap(t, cfg, func(remotecargo.BuildTarget, string) (uint64, uint64, error) { return 1, 0, nil })
	slot(t, s, "h1", "held")
	slot(t, s, "h2", "held")
	if v := snapshot(t, s); host(v, 0)["active"] != 0.0 || v["total_active"] != 2.0 {
		t.Fatal("the same-machine pool saturates at zero", host(v, 0), v["total_active"])
	}
}

func TestADisabledRemoteListsNoHostsAndProbesNothing(t *testing.T) {
	var probes atomic.Int64
	cfg := parse(t, "[build.remote]\nenabled = false\nuser = \"me\"\nhost = \"off-a\"\n")
	s := newSnap(t, cfg, func(remotecargo.BuildTarget, string) (uint64, uint64, error) { probes.Add(1); return 5, 5, nil })
	slot(t, s, "h1", "waiting")
	v := snapshot(t, s)
	if hosts := v["remote"].(map[string]any)["hosts"].([]any); len(hosts) != 0 || probes.Load() != 0 {
		t.Fatal(hosts, probes.Load())
	}
	if v["total_active"] != 0.0 || v["total_waiting"] != 1.0 || v["remote"].(map[string]any)["enabled"] != false {
		t.Fatal(v)
	}
}

func TestProbeResultsAreCachedPerTargetAndRoot(t *testing.T) {
	var probes atomic.Int64
	s := newSnap(t, twoRemoteHosts(t, "cache-a", "cache-b"), func(remotecargo.BuildTarget, string) (uint64, uint64, error) {
		probes.Add(1)
		return 1, 0, nil
	})
	snapshot(t, s)
	snapshot(t, s)
	if probes.Load() != 2 {
		t.Fatalf("each target is probed once within %v, got %d probes", CacheFor, probes.Load())
	}
}

func TestStatusReapsExpiredHeldSlotsAndReportsTheBuildConfig(t *testing.T) {
	cfg := parse(t, "[build]\nmax_concurrent = 3\ncargo_jobs = 4\ntest_threads = 1000\nlease_ttl_secs = 60\n")
	s := newSnap(t, cfg, nil)
	slot(t, s, "dead", "held")
	slot(t, s, "live", "held")
	slot(t, s, "queued", "waiting")
	if err := s.Store.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, "UPDATE build_slots SET expires_at = '2020-01-01T00:00:00.000Z' WHERE holder = 'dead'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMaxConcurrent, "")
	os.Unsetenv(envMaxConcurrent)
	v, err := s.Status(bg)
	if err != nil {
		t.Fatal(err)
	}
	slots := v["slots"].([]any)
	if len(slots) != 2 || v["active"] != 1 {
		t.Fatal("an expired held slot is reaped before listing", slots)
	}
	for _, sl := range slots {
		if sl.(map[string]any)["holder"] == "dead" {
			t.Fatal("dead holder listed")
		}
	}
	if v["max_concurrent"] != uint64(3) || v["cargo_jobs"] != 4 || v["test_threads"] != maxTestThreads || v["lease_ttl_secs"] != int64(60) {
		t.Fatal(v)
	}
	r := v["remote"].(map[string]any)
	if r["enabled"] != false || r["target"] != nil || len(r["hosts"].([]any)) != 0 {
		t.Fatal(r)
	}
}

func TestStatusWaitsForTheBuildSlotLock(t *testing.T) {
	s := newSnap(t, DefaultBuild(), nil)
	s.Lock.Lock()
	done := make(chan struct{})
	go func() {
		_, _ = s.Status(bg)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the reap must hold the build slot lock")
	case <-time.After(50 * time.Millisecond):
	}
	s.Lock.Unlock()
	<-done
}

func TestTheRemoteCellCarriesTheLastHealthOfEachTarget(t *testing.T) {
	s := newSnap(t, twoRemoteHosts(t, "health-a", "health-b"), func(remotecargo.BuildTarget, string) (uint64, uint64, error) { return 0, 0, nil })
	body := `{"reachable":false,"checked_at":"2026-01-01T00:00:00.000Z","target":"me@health-a:22","reason":"timeout"}`
	if err := os.WriteFile(filepath.Join(s.DataDir, "remote-cargo-health.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	v := snapshot(t, s)
	r := v["remote"].(map[string]any)
	if r["target"] != "me@health-a:22" || r["remote_reachable"] != false || r["reason"] != "timeout" || r["checked_at"] != "2026-01-01T00:00:00.000Z" {
		t.Fatal(r)
	}
	if h := host(v, 1); h["remote_reachable"] != nil || h["target"] != "me@health-b:22" || h["local"] != false {
		t.Fatal("a health record of another target is not this one's", h)
	}
}

func TestBuildConfigClampsAndRejectsLikeRust(t *testing.T) {
	if b := parse(t, "[build]\ncargo_jobs = 0\n"); b.CargoJobs != defaultCargoJobs {
		t.Fatal(b.CargoJobs)
	}
	if b := parse(t, "[build]\ncargo_jobs = 999\n"); b.CargoJobs != maxCargoJobs {
		t.Fatal(b.CargoJobs)
	}
	for _, bad := range []string{"[build]\nlease_ttl_secs = 5\n", "[build]\nlease_ttl_secs = 86401\n", "[build]\nmax_concurrent = -1\n", "[build.remote]\n[[build.remote.hosts]]\nuser = \"x\"\n"} {
		if _, err := ParseBuild([]byte(bad)); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
	d := parse(t, "")
	if d.MaxConcurrent != 2 || d.CargoJobs != 2 || d.TestThreads != 8 || d.LeaseTTLSecs != 180 || d.Remote.Enabled {
		t.Fatal(d)
	}
	for _, c := range []struct {
		env     string
		haveEnv bool
		file    int
		want    uint64
	}{{"18446744073709551615", true, 2, 18446744073709551615}, {"4", true, 2, 4}, {" 5 ", true, 2, 5}, {"0", true, 3, 3}, {"x", true, 3, 3}, {"", false, 0, 2}, {"9", false, 3, 3},
		{"+7", true, 2, 7}, {" +7\n", true, 2, 7}, {"+", true, 3, 3}, {"++7", true, 3, 3}, {"-7", true, 3, 3}, {"-0", true, 3, 3}, {"+0", true, 3, 3},
		{"7_0", true, 3, 3}, {"0x7", true, 3, 3}, {"7.0", true, 3, 3}, {"+18446744073709551615", true, 2, 18446744073709551615}, {"18446744073709551616", true, 3, 3}, {"+18446744073709551616", true, 3, 3},
		{"\u3000+8\u00a0", true, 3, 8}, {"\xff", true, 3, 3}} {
		if got := resolveMaxConcurrent(c.env, c.haveEnv, c.file); got != c.want {
			t.Errorf("%+v: %d", c, got)
		}
	}
}

func TestAFreshConfigKeepsTheLastGoodBuildWhenTheFileBreaks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	c := ConfigAt(path)
	if b := c.Fresh(); b.MaxConcurrent != defaultMaxConcurrent {
		t.Fatal("a missing file is the defaults", b)
	}
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 7 {
		t.Fatal(b)
	}
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 7\nlease_ttl_secs = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 7 || b.LeaseTTLSecs != defaultLeaseTTLSecs {
		t.Fatal("a broken edit keeps the last good [build]", b)
	}
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 1 {
		t.Fatal(b)
	}
	if err := os.WriteFile(path, []byte(" \n\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 1 {
		t.Fatal("a blank file keeps the in-memory [build] like Rust refresh_hot_sections", b)
	}
}

func TestAnOverflowingEnvMaxConcurrentStaysPositiveInTheStatus(t *testing.T) {
	t.Setenv(envMaxConcurrent, "18446744073709551615")
	s := newSnap(t, DefaultBuild(), nil)
	v, err := s.Status(bg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(v["max_concurrent"])
	if err != nil || string(raw) != "18446744073709551615" {
		t.Fatal(string(raw), err)
	}
}

func remoteAt(t *testing.T, host string, max int) Build {
	return parse(t, fmt.Sprintf("[build.remote]\nenabled = true\nuser = \"ubuntu\"\nhost = %q\nremote_root = \".cache/agents-manager/remote-cargo\"\nmax_concurrent = %d\n", host, max))
}

func TestAHotPoolOnThisMachineSharesItsSlotNamesWithNativeCargo(t *testing.T) {
	dir, n, ok := remoteAt(t, "127.0.0.1", 3).sameMachineSlotPool(2, "/home/u")
	if !ok || dir != "/home/u/.cache/agents-manager/remote-cargo/.slots" || n != 3 {
		t.Fatal(dir, n, ok)
	}
	for _, h := range []string{"local", "localhost"} {
		if _, _, ok := remoteAt(t, h, 1).sameMachineSlotPool(2, "/home/u"); !ok {
			t.Fatal(h, "is this machine")
		}
	}
}

func TestARemoteHostElsewhereOrADisabledPoolGatesNothingLocally(t *testing.T) {
	if _, _, ok := remoteAt(t, "r7.example", 3).sameMachineSlotPool(2, "/home/u"); ok {
		t.Fatal("a host elsewhere is not a local pool")
	}
	off := remoteAt(t, "127.0.0.1", 3)
	off.Remote.Enabled = false
	if _, _, ok := off.sameMachineSlotPool(2, "/home/u"); ok {
		t.Fatal("a disabled remote is not a local pool")
	}
}

func TestAutoPoolSizeFallsBackToTheLocalBuildMaxAndAbsoluteRootsAreKept(t *testing.T) {
	r := parse(t, "[build.remote]\nenabled = true\nuser = \"ubuntu\"\nhost = \"127.0.0.1\"\nremote_root = \"/srv/rc\"\nmax_concurrent = 0\n")
	dir, n, ok := r.sameMachineSlotPool(2, "/home/u")
	if !ok || dir != "/srv/rc/.slots" || n != 2 {
		t.Fatal(dir, n, ok)
	}
	if _, _, ok := r.sameMachineSlotPool(0, "/home/u"); ok {
		t.Fatal("a pool of zero gates nothing")
	}
}

func TestProbeResultsExpireAfterFiveSeconds(t *testing.T) {
	var probes atomic.Int64
	at := fakeClock(t)
	cfg := parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"cache-ttl\"\n")
	s := newSnap(t, cfg, func(remotecargo.BuildTarget, string) (uint64, uint64, error) { probes.Add(1); return 1, 0, nil })
	snapshot(t, s)
	*at = at.Add(5*time.Second - time.Millisecond)
	snapshot(t, s)
	if probes.Load() != 1 {
		t.Fatal("cached within 5s", probes.Load())
	}
	*at = at.Add(time.Millisecond)
	snapshot(t, s)
	if probes.Load() != 2 {
		t.Fatal("re-probed at 5s", probes.Load())
	}
}

func TestCountsAreOnlyAttachedToTheRowOfTheSameTarget(t *testing.T) {
	first := parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"row-old\"\n")
	second := parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"row-new\"\n")
	s := newSnap(t, first, func(remotecargo.BuildTarget, string) (uint64, uint64, error) { return 4, 1, nil })
	calls := 0
	s.Config = func() Build {
		calls++
		if calls == 1 {
			return first
		}
		return second
	}
	v := snapshot(t, s)
	row := host(v, 0)
	if row["target"] != "me@row-old:22" {
		t.Fatal(row)
	}
	if _, ok := row["active"]; ok || v["total_active"] != 0.0 || v["total_waiting"] != 0.0 {
		t.Fatal("a row whose target changed under us gets no counts", row, v["total_active"], v["total_waiting"])
	}
}

func fakeClock(t *testing.T) *time.Time {
	at := time.Unix(2_000_000, 0)
	prev := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = prev })
	return &at
}

func TestAFailedProbeIsCachedLikeASuccessfulOne(t *testing.T) {
	at := fakeClock(t)
	var probes atomic.Int64
	cfg := parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"cache-fail\"\n")
	s := newSnap(t, cfg, func(remotecargo.BuildTarget, string) (uint64, uint64, error) {
		probes.Add(1)
		return 0, 0, errors.New("down")
	})
	if v := snapshot(t, s); host(v, 0)["active"] != nil {
		t.Fatal(host(v, 0))
	}
	*at = at.Add(CacheFor - time.Millisecond)
	snapshot(t, s)
	if probes.Load() != 1 {
		t.Fatal("a failure is cached for 5s too", probes.Load())
	}
	*at = at.Add(time.Millisecond)
	snapshot(t, s)
	if probes.Load() != 2 {
		t.Fatal("a cached failure expires at 5s", probes.Load())
	}
}

func TestAProbeIsAbandonedAfterTwoAndAHalfSeconds(t *testing.T) {
	fakeClock(t)
	fire := make(chan time.Time)
	var waited []time.Duration
	prev := after
	after = func(d time.Duration) <-chan time.Time { waited = append(waited, d); return fire }
	t.Cleanup(func() { after = prev })
	release := make(chan struct{})
	started := make(chan struct{})
	cfg := parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"slow-probe\"\n")
	s := newSnap(t, cfg, func(remotecargo.BuildTarget, string) (uint64, uint64, error) {
		close(started)
		<-release
		return 9, 9, nil
	})
	got := make(chan map[string]any, 1)
	go func() {
		v, err := s.Snapshot(bg)
		if err != nil {
			t.Error(err)
		}
		got <- v
	}()
	<-started
	select {
	case <-got:
		t.Fatal("the snapshot waits for the probe until the deadline")
	default:
	}
	fire <- time.Time{}
	v := <-got
	close(release)
	row := v["remote"].(map[string]any)["hosts"].([]any)[0].(map[string]any)
	if row["active"] != nil || v["total_active"] != uint64(0) {
		t.Fatal("an abandoned probe is null", row, v["total_active"])
	}
	if len(waited) != 1 || waited[0] != 2500*time.Millisecond {
		t.Fatal("2s limit plus 500ms grace", waited)
	}
}

func TestTheSSHProbeUsesTheTwoSecondLimit(t *testing.T) {
	var limit time.Duration
	prev := slotCounts
	slotCounts = func(_ remotecargo.BuildTarget, _ string, d time.Duration) (uint64, uint64, error) {
		limit = d
		return 1, 2, nil
	}
	t.Cleanup(func() { slotCounts = prev })
	cfg := parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"ssh-limit\"\n")
	if a, w, err := SSHProbe(cfg.Remote.Targets()[0], t.TempDir()); err != nil || a != 1 || w != 2 || limit != 2*time.Second {
		t.Fatal(a, w, err, limit)
	}
}

func TestEveryRemoteHostIsProbedConcurrently(t *testing.T) {
	fakeClock(t)
	var arrived sync.WaitGroup
	arrived.Add(2)
	both := make(chan struct{})
	go func() { arrived.Wait(); close(both) }()
	s := newSnap(t, twoRemoteHosts(t, "par-a", "par-b"), func(remotecargo.BuildTarget, string) (uint64, uint64, error) {
		arrived.Done()
		select {
		case <-both:
			return 1, 0, nil
		case <-time.After(10 * time.Second):
			return 0, 0, errors.New("the other host was never probed at the same time")
		}
	})
	v := snapshot(t, s)
	if host(v, 0)["active"] != 1.0 || host(v, 1)["active"] != 1.0 {
		t.Fatal(host(v, 0), host(v, 1))
	}
}

func TestTheShadowSnapshotNeverRunsTheLockingCountScript(t *testing.T) {
	prev := slotCounts
	slotCounts = func(remotecargo.BuildTarget, string, time.Duration) (uint64, uint64, error) {
		t.Error("shadow must not flock the remote .slots/.queue")
		return 0, 0, nil
	}
	t.Cleanup(func() { slotCounts = prev })
	store, _ := testdb.ShadowStore(t, "")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"shadow-host\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewShadow(store, t.TempDir(), cfgPath, t.TempDir(), true)
	s.Lock = &sync.Mutex{}
	v, err := s.Snapshot(bg)
	if err != nil {
		t.Fatal(err)
	}
	row := v["remote"].(map[string]any)["hosts"].([]any)[0].(map[string]any)
	if row["active"] != nil || row["waiting"] != nil {
		t.Fatal("shadow reports the remote counts as unknown", row)
	}
}

func TestAHotReloadParsesTheWholeFileLikeRust(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	c := ConfigAt(path)
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 7 {
		t.Fatal(b)
	}
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 9\n\n[agents]\nuser_time_zone = 5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 7 {
		t.Fatal("a type error in another section fails parse_config and keeps the in-memory [build]", b)
	}
	if err := os.WriteFile(path, []byte("[build]\nmax_concurrent = 9\n\n[agents]\nuser_time_zone = \"UTC\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 9 {
		t.Fatal(b)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if b := c.Fresh(); b.MaxConcurrent != 9 {
		t.Fatal("a deleted file has no mtime and keeps the in-memory [build] like Rust", b)
	}
}

func TestTheLeaseTTLBoundsAreInclusive(t *testing.T) {
	for _, ok := range []int{minLeaseTTLSecs, maxLeaseTTLSecs} {
		if b := parse(t, fmt.Sprintf("[build]\nlease_ttl_secs = %d\n", ok)); b.LeaseTTLSecs != int64(ok) {
			t.Fatal(b)
		}
	}
	for _, bad := range []int{9, 86401} {
		if _, err := ParseBuild([]byte(fmt.Sprintf("[build]\nlease_ttl_secs = %d\n", bad))); err == nil {
			t.Errorf("%d must be rejected", bad)
		}
	}
}

func TestStatusListsSlotsBySinceWithNullsKept(t *testing.T) {
	s := newSnap(t, DefaultBuild(), nil)
	if err := s.Store.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, `INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at) VALUES
			('z-third', 't1', NULL, NULL, 'local', 'waiting', '2099-01-03T00:00:00.000Z', '2099-01-03T00:00:00.000Z', NULL),
			('m-first', 't2', 'b9', 'test', 'local', 'held', '2099-01-01T00:00:00.000Z', '2099-01-01T00:00:00.000Z', '2099-01-01T00:05:00.000Z'),
			('a-second', 't3', NULL, 'test', 'local', 'waiting', '2099-01-02T00:00:00.000Z', '2099-01-02T00:00:00.000Z', NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	v, err := s.Status(bg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := serdejson.MarshalSorted(v["slots"])
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"bot_id":"b9","expires_at":"2099-01-01T00:05:00.000Z","holder":"m-first","host":"local","last_seen":"2099-01-01T00:00:00.000Z","purpose":"test","since":"2099-01-01T00:00:00.000Z","status":"held"},` +
		`{"bot_id":null,"expires_at":null,"holder":"a-second","host":"local","last_seen":"2099-01-02T00:00:00.000Z","purpose":"test","since":"2099-01-02T00:00:00.000Z","status":"waiting"},` +
		`{"bot_id":null,"expires_at":null,"holder":"z-third","host":"local","last_seen":"2099-01-03T00:00:00.000Z","purpose":null,"since":"2099-01-03T00:00:00.000Z","status":"waiting"}]`
	if string(raw) != want {
		t.Fatalf("got  %s\nwant %s", raw, want)
	}
}

func TestStatusReapsAHeldSlotExpiringExactlyNow(t *testing.T) {
	at := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	defer db.SetNowFunc(func() time.Time { return at })()
	s := newSnap(t, DefaultBuild(), nil)
	if err := s.Store.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, `INSERT INTO build_slots (holder, token, bot_id, purpose, host, status, since, last_seen, expires_at) VALUES
			('edge', 't1', NULL, 'test', 'local', 'held', '2098-01-01T00:00:00.000Z', '2098-01-01T00:00:00.000Z', '2099-01-01T00:00:00.000Z'),
			('next', 't2', NULL, 'test', 'local', 'held', '2098-01-01T00:00:00.000Z', '2098-01-01T00:00:00.000Z', '2099-01-01T00:00:00.001Z')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	v, err := s.Status(bg)
	if err != nil {
		t.Fatal(err)
	}
	if sl := v["slots"].([]any); len(sl) != 1 || sl[0].(map[string]any)["holder"] != "next" {
		t.Fatal("expires_at <= now is reaped, one millisecond later is kept", sl)
	}
}

func TestAHealthRecordWithoutAReasonReportsNull(t *testing.T) {
	s := newSnap(t, twoRemoteHosts(t, "noreason-a", "noreason-b"), func(remotecargo.BuildTarget, string) (uint64, uint64, error) { return 0, 0, nil })
	body := `{"reachable":true,"checked_at":"2026-01-01T00:00:00.000Z","target":"me@noreason-a:22"}`
	if err := os.WriteFile(filepath.Join(s.DataDir, "remote-cargo-health.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	v := snapshot(t, s)
	r := v["remote"].(map[string]any)
	if reason, ok := r["reason"]; !ok || reason != nil || r["remote_reachable"] != true {
		t.Fatal("a reachable record has no reason and Rust reports null", r)
	}
	if reason, ok := host(v, 0)["reason"]; !ok || reason != nil {
		t.Fatal(host(v, 0))
	}
}

func TestTheProbeCacheKeyIncludesTheRemoteRoot(t *testing.T) {
	var probes atomic.Int64
	s := newSnap(t, parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"root-a\"\nremote_root = \"r1\"\n"), func(remotecargo.BuildTarget, string) (uint64, uint64, error) {
		probes.Add(1)
		return 1, 0, nil
	})
	snapshot(t, s)
	s.Config = func() Build {
		return parse(t, "[build.remote]\nenabled = true\nuser = \"me\"\nhost = \"root-a\"\nremote_root = \"r2\"\n")
	}
	snapshot(t, s)
	if probes.Load() != 2 {
		t.Fatalf("another remote_root on the same target is another pool, got %d probes", probes.Load())
	}
}

func TestASameMachineHostIsRecognisedAfterTrimming(t *testing.T) {
	for _, h := range []string{" local ", "\tlocalhost", "127.0.0.1\n"} {
		if !isSameMachine(h) {
			t.Errorf("%q is this machine", h)
		}
	}
	if isSameMachine("local1") {
		t.Fatal("local1 is not this machine")
	}
}
