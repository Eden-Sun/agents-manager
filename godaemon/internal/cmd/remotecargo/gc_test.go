package remotecargo

import (
	"fmt"
	"slices"
	"testing"
)

const gcRoot = "/home/u/.cache/agents-manager/remote-cargo"

func gcDir(leaf string, locked, busy bool, idle uint64) remoteDir {
	return remoteDir{Path: gcRoot + "/" + leaf, Locked: locked, Busy: busy, IdleSecs: idle}
}

func gcHandshake(dirs []remoteDir, disk *[2]uint64) handshake {
	h := handshake{
		Root:  gcRoot,
		Dir:   gcRoot + "/0123456789abcdef/shared",
		Token: "0123456789abcdef0123456789abcdef",
		Dirs:  dirs,
	}
	if disk != nil {
		h.HasDisk, h.DiskFree, h.DiskTotal = true, disk[0], disk[1]
	}
	return h
}

func sortedStrings(xs []string) []string {
	out := slices.Clone(xs)
	slices.Sort(out)
	return out
}

func TestGCPicksIdleOrphansAndNeverTouchesDirectoryInUse(t *testing.T) {
	t.Parallel()
	old := uint64(orphanIdleSecs + 1)
	h := gcHandshake([]remoteDir{
		gcDir("00000000000000aa/111", false, false, old),
		gcDir("00000000000000aa/job-9-1", false, false, old),
		gcDir("00000000000000aa/222", false, true, old*50),
		gcDir("00000000000000aa/job-9-2", true, false, old*50),
		gcDir("00000000000000aa/333", false, false, orphanIdleSecs-1),
		gcDir("0123456789abcdef/shared", false, false, old*50),
	}, &[2]uint64{80, 100})
	want := []string{gcRoot + "/00000000000000aa/111", gcRoot + "/00000000000000aa/job-9-1"}
	if got := selectGC(h, defaultGCPolicy()); !slices.Equal(got, want) {
		t.Fatalf("selectGC = %v, want %v", got, want)
	}
}

func TestGCSharedTargetIsCacheUnlessDiskIsRunningOut(t *testing.T) {
	t.Parallel()
	dirs := []remoteDir{
		gcDir("00000000000000aa/shared", false, false, orphanIdleSecs+1),
		gcDir("00000000000000bb/shared", false, false, sharedIdleSecs+1),
		gcDir("00000000000000cc/shared", true, false, sharedIdleSecs*10),
	}
	roomy := selectGC(gcHandshake(dirs, &[2]uint64{50, 100}), defaultGCPolicy())
	if !slices.Equal(roomy, []string{gcRoot + "/00000000000000bb/shared"}) {
		t.Fatalf("roomy = %v", roomy)
	}
	full := selectGC(gcHandshake(dirs, &[2]uint64{10, 100}), defaultGCPolicy())
	want := []string{gcRoot + "/00000000000000aa/shared", gcRoot + "/00000000000000bb/shared"}
	if !slices.Equal(full, want) {
		t.Fatalf("full disk = %v, want %v", full, want)
	}
}

func TestGCSharedTargetsReclaimedByAgeAndCountCapOldestFirst(t *testing.T) {
	t.Parallel()
	dirs := []remoteDir{
		gcDir("00000000000000a1/shared", false, false, 7*3600),
		gcDir("00000000000000a2/shared", false, false, 5*3600),
		gcDir("00000000000000a3/shared", false, false, 4*3600),
		gcDir("00000000000000a4/shared", false, false, 3*3600),
		gcDir("00000000000000a5/shared", false, false, 2*3600),
		gcDir("00000000000000aa/shared", false, false, 3600),
		gcDir("00000000000000a6/shared", false, false, 30*60),
		gcDir("00000000000000a7/shared", false, false, 5*60),
		gcDir("00000000000000a8/shared", true, false, 20*3600),
		gcDir("00000000000000a9/shared", false, true, 20*3600),
	}
	pick := func(p gcPolicy) []string {
		return sortedStrings(selectGC(gcHandshake(dirs, &[2]uint64{80, 100}), p))
	}
	names := func(ns ...string) []string {
		out := make([]string, len(ns))
		for i, n := range ns {
			out[i] = fmt.Sprintf("%s/00000000000000%s/shared", gcRoot, n)
		}
		return out
	}
	cases := []struct {
		policy gcPolicy
		want   []string
	}{
		{gcPolicy{SharedIdleSecs: 6 * 3600, MaxShared: 0}, names("a1")},
		{gcPolicy{SharedIdleSecs: 6 * 3600, MaxShared: 10}, names("a1")},
		{gcPolicy{SharedIdleSecs: 6 * 3600, MaxShared: 6}, names("a1", "a2", "a3", "a4", "a5")},
		{gcPolicy{SharedIdleSecs: 6 * 3600, MaxShared: 1}, names("a1", "a2", "a3", "a4", "a5", "a6", "aa")},
	}
	for _, c := range cases {
		if got := pick(c.policy); !slices.Equal(got, sortedStrings(c.want)) {
			t.Fatalf("policy %+v = %v, want %v", c.policy, got, sortedStrings(c.want))
		}
	}
}

func TestGCPolicyComesFromRemoteSettings(t *testing.T) {
	t.Parallel()
	if got := defaultGCPolicy(); got != (gcPolicy{SharedIdleSecs: 3 * 3600, MaxShared: 12}) {
		t.Fatalf("default = %+v", got)
	}
	cfg := defaultRemote()
	cfg.SharedIdleHours, cfg.MaxSharedDirs = 0, 3
	if got := gcPolicyFromCfg(cfg); got != (gcPolicy{SharedIdleSecs: 3600, MaxShared: 3}) {
		t.Fatalf("from cfg = %+v", got)
	}
	old, err := parseRemote([]byte("host = \"h\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := gcPolicyFromCfg(old); got != defaultGCPolicy() {
		t.Fatalf("old config = %+v, want defaults", got)
	}
}

func TestGCOnlyNamesDirectoriesInItsOwnLayout(t *testing.T) {
	t.Parallel()
	old := uint64(sharedIdleSecs * 10)
	foreign := []string{
		"/etc/00000000000000aa/111",
		gcRoot + "-other/00000000000000aa/111",
		gcRoot + "/nothex/111",
		gcRoot + "/00000000000000AA/111",
		gcRoot + "/00000000000000aa/src",
		gcRoot + "/00000000000000aa/12-3",
		gcRoot + "/00000000000000aa/job-",
		gcRoot + "/00000000000000aa/111/nested",
		gcRoot + "/00000000000000aa/..",
	}
	var dirs []remoteDir
	for _, p := range foreign {
		dirs = append(dirs, remoteDir{Path: p, IdleSecs: old})
	}
	if got := selectGC(gcHandshake(dirs, &[2]uint64{1, 100}), defaultGCPolicy()); len(got) != 0 {
		t.Fatalf("foreign paths must never be named: %v", got)
	}
	if k, ok := leafOf(gcRoot, gcRoot+"/00000000000000aa/shared"); !ok || k != leafShared {
		t.Fatalf("shared leaf = %v, %v", k, ok)
	}
	if k, ok := leafOf(gcRoot, gcRoot+"/00000000000000aa/job-12-34"); !ok || k != leafJob {
		t.Fatalf("job leaf = %v, %v", k, ok)
	}
	if k, ok := leafOf(gcRoot, gcRoot+"/00000000000000aa/4711"); !ok || k != leafJob {
		t.Fatalf("pid leaf = %v, %v", k, ok)
	}
}
