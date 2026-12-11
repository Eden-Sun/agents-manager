package buildcounts

import "testing"

func TestTheGrantSlotPoolUsesTheEffectiveBuildMax(t *testing.T) {
	t.Setenv(envMaxConcurrent, "+5")
	r := remoteAt(t, "127.0.0.1", 0)
	if dir, n, ok := r.SameMachineSlotPool("/home/u"); !ok || n != 5 || dir != "/home/u/.cache/agents-manager/remote-cargo/.slots" {
		t.Fatal("Rust passes cfg.max_concurrent(), which takes AM_BUILD_MAX_CONCURRENT", dir, n, ok)
	}
}

func TestSlotPoolPathsJoinLikeRustPathOnEachPlatform(t *testing.T) {
	for _, c := range []struct{ goos, base, p, want string }{
		{"linux", "/home/u", "rc//root/", "/home/u/rc//root/"},
		{"linux", "/home/u/", "rc", "/home/u/rc"},
		{"linux", "/home/u", "/srv/rc", "/srv/rc"},
		{"linux", "", "rc", "rc"},
		{"linux", "/home/u", "", "/home/u/"},
		{"darwin", "/Users/u", "rc", "/Users/u/rc"},
		{"windows", `C:\Users\u`, `rc\root`, `C:\Users\u\rc\root`},
		{"windows", `C:\Users\u\`, "rc", `C:\Users\u\rc`},
		{"windows", `C:\Users\u`, `D:\rc`, `D:\rc`},
		{"windows", `C:\Users\u`, `d:rc`, `d:rc`},
		{"windows", `C:\Users\u`, `\rc`, `C:\rc`},
		{"windows", `\\srv\share\u`, `/rc`, `\\srv\share/rc`},
		{"windows", `C:\Users\u`, `\\srv\share\rc`, `\\srv\share\rc`},
		{"windows", `C:\Users\u/`, "rc", `C:\Users\u/rc`},
		{"windows", `C:\Users\u`, `D:`, `D:`},
		{"windows", `D:`, ".slots", `D:.slots`},
		{"windows", `d:`, ".slots", `d:.slots`},
		{"windows", `D:foo`, ".slots", `D:foo\.slots`},
		{"windows", `D:`, `\rc`, `D:\rc`},
		{"windows", `D:\`, ".slots", `D:\.slots`},
		{"windows", `\\srv\share`, ".slots", `\\srv\share\.slots`},
		{"windows", `\\srv\share\`, ".slots", `\\srv\share\.slots`},
		{"windows", `//srv/share`, ".slots", `//srv/share\.slots`},
		{"windows", `C:\Users\u`, `\\srv\share`, `\\srv\share`},
		{"windows", `\\srv\share\u`, `\rc`, `\\srv\share\rc`},
	} {
		if got := joinFor(c.goos, c.base, c.p); got != c.want {
			t.Errorf("%s join(%q, %q) = %q, want %q", c.goos, c.base, c.p, got, c.want)
		}
	}
}

func TestADriveOnlyRemoteRootStaysDriveRelativeOnWindows(t *testing.T) {
	if got := joinFor("windows", joinFor("windows", `C:\Users\u`, `D:`), ".slots"); got != `D:.slots` {
		t.Fatal(got)
	}
}
