//go:build unix

package remotecargo

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnOldSingleHostConfigTakesExactlyTheOldPath(t *testing.T) {
	f := newFakeRemote(t, 60, "exit 0\n")
	if err := os.WriteFile(filepath.Join(f.cwd, "src", "lib.rs"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(f.base, "c.toml")
	body := "[build.remote]\nenabled = true\nhost = \"fake\"\nuser = \"me\"\nremote_root = \"" + f.cfg.RemoteRoot + "\"\ncargo_jobs = 1\ntimeout_secs = 60\n"
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	off := decide(cfg, []string{"test"}, nil, EngineCargo, io.Discard)
	if off.Local || len(off.Hosts) != 1 {
		t.Fatalf("old config must offload to exactly one host: %+v", off)
	}
	if usable, skipped := usableTargets(off.Hosts); len(usable) != 1 || len(skipped) != 0 {
		t.Fatalf("a single usable host must not warn: usable=%d skipped=%v", len(usable), skipped)
	}

	bin := filepath.Join(f.base, "fakebin")
	if err := os.Rename(filepath.Join(bin, "ssh"), filepath.Join(bin, "ssh-real")); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(f.base, "ssh.log")
	writeExecFile(t, filepath.Join(bin, "ssh"), "for a; do last=$a; done\nprintf '%s\\n=====\\n' \"$last\" >> '"+log+"'\nexec '"+filepath.Join(bin, "ssh-real")+"' \"$@\"\n")

	for round, want := range []int{5, 4} {
		var out, errw lockedBuf
		rc := runOffload(f.offloadEnv(&out, &errw), off.Hosts, f.cwd, []string{"test"}, newDeadline(60), fmt.Sprintf("call-old-%d", round), EngineCargo)
		if rc != 0 {
			t.Fatalf("round %d: rc=%d stderr=%s", round, rc, errw.String())
		}
		raw, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		var calls []string
		for _, c := range strings.Split(string(raw), "\n=====\n") {
			if strings.TrimSpace(c) != "" {
				calls = append(calls, c)
			}
		}
		if len(calls) != want {
			t.Fatalf("round %d: ssh calls = %d, want %d (same as before the change):\n%s", round, len(calls), want, strings.Join(calls, "\n---\n"))
		}
		var guards []string
		for _, c := range calls {
			if strings.Contains(c, "HUP PIPE") {
				guards = append(guards, c)
			}
		}
		if len(guards) != 1 {
			t.Fatalf("round %d: guard opened %d times, want once", round, len(guards))
		}
		if !strings.Contains(guards[0], "try=0;") || !strings.Contains(guards[0], "maxload=0") {
			t.Fatalf("round %d: the old path must use a normal guard, not a trial or a load check", round)
		}
		if err := os.Remove(log); err != nil {
			t.Fatal(err)
		}
	}
}
