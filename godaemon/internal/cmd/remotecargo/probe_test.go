package remotecargo

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runShScript(t *testing.T, script string, env ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = append([]string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin"}, env...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, out.String(), errb.String()
}

func TestProbeWithoutCargoIsReportedAsMissingToolchain(t *testing.T) {
	t.Parallel()
	p := parseProbe("OS=Linux\nARCH=x86_64\nCARGO=\n")
	if p.OS != "Linux" || p.Arch != "x86_64" || !p.CargoMissing() || p.CargoVersion != "" {
		t.Fatalf("probe = %+v", p)
	}
	p = parseProbe("OS=Linux\nARCH=x86_64\nCARGO=/home/user/.cargo/bin/cargo\ncargo 1.90.0 (abc 2026-08-01)\n")
	if p.CargoMissing() || p.CargoPath != "/home/user/.cargo/bin/cargo" || p.CargoVersion != "cargo 1.90.0 (abc 2026-08-01)" {
		t.Fatalf("probe = %+v", p)
	}
}

func TestProbeTellsMissingClippyApartFromMissingCargo(t *testing.T) {
	t.Parallel()
	_, none, _ := runShScript(t, probeSh)
	if !strings.Contains(none, "\nCARGO=\n") {
		t.Fatalf("no-cargo output:\n%s", none)
	}
	if p := parseProbe(none); !p.CargoMissing() || p.ClippyVersion != "" {
		t.Fatalf("no cargo: %+v", p)
	}

	noClippy := "cargo() { case \"$1\" in --version) echo 'cargo 1.90.0' ;; *) return 1 ;; esac; }\n"
	_, out, _ := runShScript(t, noClippy+probeSh)
	p := parseProbe(out)
	if p.CargoMissing() || p.CargoVersion != "cargo 1.90.0" || !p.ClippyMissing() {
		t.Fatalf("no clippy: %+v\n%s", p, out)
	}

	both := "cargo() { case \"$1\" in --version) echo 'cargo 1.90.0' ;; clippy) echo 'clippy 0.1.90 (abc 2026-08-01)' ;; esac; }\n"
	_, out, _ = runShScript(t, both+probeSh)
	if p := parseProbe(out); p.ClippyVersion != "clippy 0.1.90 (abc 2026-08-01)" || p.ClippyMissing() {
		t.Fatalf("both: %+v\n%s", p, out)
	}
}

func TestInstallOnHostWithCargoAddsClippyWhenRustupCanProvideIt(t *testing.T) {
	t.Parallel()
	sandbox := t.TempDir()
	cargo := "cargo() { case \"$1\" in --version) echo 'cargo 1.90.0' ;; clippy) [ -e \"$AM_TEST_SANDBOX/clippy\" ] && echo 'clippy 0.1.90' ;; esac; }\n"
	rustup := "rustup() { [ \"$*\" = 'component add clippy' ] && : > \"$AM_TEST_SANDBOX/clippy\"; }\n"
	env := []string{"AM_TEST_SANDBOX=" + sandbox}
	_, out, _ := runShScript(t, cargo+rustup+installSh, env...)
	if !strings.Contains(out, "ALREADY=cargo 1.90.0") || strings.Contains(out, "CLIPPY_MISSING") {
		t.Fatalf("with rustup:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(sandbox, "clippy")); err != nil {
		t.Fatal("rustup component add was not run")
	}
	_, out, _ = runShScript(t, cargo+installSh, "AM_TEST_SANDBOX="+t.TempDir())
	if !strings.Contains(out, "CLIPPY_MISSING=1") {
		t.Fatalf("without rustup the missing clippy must be reported:\n%s", out)
	}
}

func TestInstallAndProbeReachCargoBinOnThePath(t *testing.T) {
	t.Parallel()
	if !strings.Contains(probeSh, "$HOME/.cargo/bin:$PATH") || !strings.Contains(installSh, "$HOME/.cargo/bin:$PATH") {
		t.Fatal("probe and install must put ~/.cargo/bin first on PATH")
	}
	for _, want := range []string{"if command -v cargo >/dev/null 2>&1; then\nprintf 'ALREADY='", "--profile minimal --component clippy", "--no-modify-path", "CC_MISSING=1"} {
		if !strings.Contains(installSh, want) {
			t.Fatalf("install script misses %q", want)
		}
	}
}

func TestLoginShellWrapperSurvivesAFishLikeLoginShell(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	fakeCargo := "#!/bin/sh\ncase \"$1\" in --version) echo 'cargo 1.90.0' ;; clippy) echo 'clippy 0.1.90' ;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "cargo"), []byte(fakeCargo), 0o755); err != nil {
		t.Fatal(err)
	}
	fish := `case "$1" in "sh -c "*) ;; *) exit 3 ;; esac; eval "set -- $1"; exec sh -c "$3"`
	run := func(arg string) (int, string) {
		code, out, _ := runShScript(t, `sh -c '`+strings.ReplaceAll(fish, "'", `'\''`)+`' fish "$AM_ARG"`, "AM_ARG="+arg, "PATH="+bin+":/usr/bin:/bin")
		return code, out
	}
	if code, _ := run(probeSh); code != 3 {
		t.Fatalf("a bare script must be rejected by the login shell, exit = %d", code)
	}
	if code, out := run(loginShellArg(probeSh)); code == 3 || !strings.Contains(out, "OS=") {
		t.Fatalf("wrapped probe: exit = %d, out = %q", code, out)
	}
	if code, out := run(loginShellArg(installSh)); code == 3 || !strings.Contains(out, "ALREADY=") {
		t.Fatalf("wrapped install: exit = %d, out = %q", code, out)
	}
}
