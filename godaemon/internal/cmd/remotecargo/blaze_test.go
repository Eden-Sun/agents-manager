package remotecargo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeExec(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestBlazeRunScriptUsesHostLocalGuardedToolsAndPropagatesExit(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := filepath.Join(base, "remote home")
	remote := filepath.Join(base, "remote source with spaces")
	cargoBin := filepath.Join(home, ".cargo", "bin")
	blazeBin := filepath.Join(home, ".local", "share", "agents-manager", "blaze", "bin")
	for _, d := range []string{remote, cargoBin, blazeBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const token = "feedfacefeedfacefeedfacefeedface"
	if err := os.WriteFile(remote+".owner", []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	rustc := filepath.Join(home, ".rustup", "toolchains", "1.99.0", "bin", "rustc")
	writeExec(t, rustc, "#!/bin/sh\nexit 0\n")
	argsLog := filepath.Join(base, "cargo args.log")
	writeExec(t, filepath.Join(cargoBin, "rustup"), "#!/bin/sh\n[ \"$*\" = 'which --toolchain 1.99.0 rustc' ] || exit 39\nprintf '%s\\n' \"$FAKE_RUSTC\"\n")
	writeExec(t, filepath.Join(cargoBin, "cargo"), `#!/bin/sh
if [ "$1" = "--list" ]; then
  printf 'Installed Commands:\n    blaze %s\n' "$AGM_BLAZE_BIN/cargo-blaze"
  exit 0
fi
printf '%s\n' "$@" > '`+argsLog+`'
exit "${FAKE_EXIT:-0}"
`)
	writeExec(t, filepath.Join(blazeBin, "cargo"), "#!/bin/sh\nexit 96\n")
	writeExec(t, filepath.Join(blazeBin, "rustup"), "#!/bin/sh\nexit 95\n")
	writeExec(t, filepath.Join(blazeBin, "cargo-blaze"), "#!/bin/sh\nexit 0\n")
	writeExec(t, filepath.Join(blazeBin, "ra-jit"), "#!/bin/sh\nexit 0\n")
	if err := os.WriteFile(filepath.Join(blazeBin, ".agm-blaze-memory-v1"), []byte("verified fixture\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	script, err := engineRunScript(EngineBlaze, remote, "", token, 3, 5, []string{"test", "-p", "package with spaces", "filter 'with quotes'", "", "--", "--test-threads=2"})
	if err != nil {
		t.Fatal(err)
	}
	run := func(fakeExit string) (int, string) {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = []string{
			"HOME=" + home,
			"PATH=/usr/bin:/bin",
			"FAKE_RUSTC=" + rustc,
			"FAKE_EXIT=" + fakeExit,
			"CARGO_HOME=" + filepath.Join(home, ".cargo"),
			"AGM_BLAZE_BIN=" + blazeBin,
			"AGM_BLAZE_RUNTIME_HOME=" + filepath.Join(home, "host runtime with spaces"),
			"RUSTC=/inherited/wrong-rustc",
			"RUSTC_WRAPPER=/inherited/wrapper",
		}
		out, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return code, string(out)
	}
	if code, out := run("0"); code != 0 {
		t.Fatalf("success path exit = %d\n%s", code, out)
	}
	raw, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("fake cargo was not reached: %v", err)
	}
	got := string(raw)
	for _, want := range []string{"blaze", "test", "package with spaces", "filter 'with quotes'", "--test-threads=2"} {
		if !strings.Contains(got, want) {
			t.Fatalf("cargo args %q missing %q", got, want)
		}
	}
	if code, out := run("7"); code != 7 {
		t.Fatalf("fake failure must propagate exactly once: exit = %d\n%s", code, out)
	}
}

func TestBlazeRejectsUnsafeArgsBeforeAnyRemoteWork(t *testing.T) {
	t.Parallel()
	if _, err := engineRunScript(EngineBlaze, "/d", "", "t", 1, 0, []string{"build"}); err == nil {
		t.Fatal("blaze build must be refused")
	}
}
