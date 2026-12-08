package remotecargo

import "testing"

func TestCargoOnlyVerificationCommandsAreOffloaded(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{"c", "check", "t", "test", "clippy"} {
		if !eligibleCargo([]string{cmd}) {
			t.Fatalf("%s must be offloaded", cmd)
		}
	}
	for _, cmd := range []string{"build", "run", "bench", "doc", "install", "metadata"} {
		if eligibleCargo([]string{cmd}) {
			t.Fatalf("%s must stay local", cmd)
		}
	}
	for _, ok := range [][]string{
		{"--locked", "test"}, {"-q", "check"}, {"--color", "always", "clippy"}, {"--color=never", "t"},
		{"-v", "--locked", "test", "--", "x"}, {"clippy", "--all-targets", "-p", "x"}, {"clippy", "--", "-D", "warnings"},
		{"clippy", "--", "--fix"}, {"test", "--", "--target-dir=filter"}, {"check", "--release"}, {"test", "--profile", "release"},
	} {
		if !eligibleCargo(ok) {
			t.Fatalf("%v must be offloaded", ok)
		}
	}
	for _, no := range [][]string{
		{"+nightly", "test"}, {"-C", "x", "test"}, {"--offline", "test"}, {"--frozen", "check"},
		{"-Z", "unstable-options", "check"}, {"--config", "a=b", "test"}, {"--locked", "build"}, {"--locked"}, {},
	} {
		if eligibleCargo(no) {
			t.Fatalf("%v must stay local", no)
		}
	}
	for _, local := range [][]string{
		{"clippy", "--fix"}, {"clippy", "--all-targets", "--fix", "--allow-dirty"}, {"-q", "clippy", "--fix", "--", "-D", "warnings"},
		{"check", "--target-dir", "/other/cache"}, {"test", "--target-dir=/other/cache"},
		{"clippy", "--config", "build.target-dir='elsewhere'"}, {"check", "--config=build.build-dir='elsewhere'"},
	} {
		if eligibleCargo(local) {
			t.Fatalf("%v must stay local", local)
		}
	}
}

func TestBlazeAcceptsOnlySafeTestCheck(t *testing.T) {
	t.Parallel()
	for _, ok := range [][]string{
		{"test"}, {"check"}, {"t"}, {"c"}, {"--color", "always", "test", "-p", "crate", "a filter"},
		{"-q", "check", "--workspace", "--all-targets"}, {"test", "--", "--test-threads=2", "filter with spaces"},
	} {
		if !EligibleWithEngine(ok, EngineBlaze) {
			t.Fatalf("blaze must accept %v", ok)
		}
	}
	for _, no := range [][]string{
		{"build"}, {"run"}, {"clippy"}, {"metadata"}, {"test", "--release"}, {"check", "--profile", "release"},
		{"test", "--target", "aarch64-apple-darwin"}, {"check", "--target-dir", "/other/cache"},
		{"test", "--config", "build.target-dir='/other/cache'"}, {"+nightly", "test"}, {"test", "-Z", "unstable-options"},
		{"check", "--offline"}, {"test", "--unknown-unsafe-option"}, {"check", "--", "--cfg", "custom"}, {},
	} {
		if EligibleWithEngine(no, EngineBlaze) {
			t.Fatalf("blaze must reject %v", no)
		}
	}
	if msg, ok := ensureEngineEnabled(EngineCargo, []string{"build"}); !ok || msg != "" {
		t.Fatal("cargo engine is unconditionally enabled")
	}
	if _, ok := ensureEngineEnabled(EngineBlaze, []string{"check"}); !ok {
		t.Fatal("blaze check must be enabled")
	}
	if msg, ok := ensureEngineEnabled(EngineBlaze, []string{"clippy"}); ok || msg != blazeArgsUnsupportedMessage {
		t.Fatalf("blaze clippy = (%q, %v), want rejection", msg, ok)
	}
}

func TestEnvBlockingOffload(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"RUSTFLAGS=-D":                  "RUSTFLAGS",
		"CARGO_PROFILE_DEV_OPT_LEVEL=1": "CARGO_PROFILE_DEV_OPT_LEVEL",
		"CARGO_TARGET_X86_RUSTFLAGS=a":  "CARGO_TARGET_X86_RUSTFLAGS",
		"RUSTFLAGS=":                    "",
		"HOME=/x":                       "",
	}
	for kv, want := range cases {
		if got := EnvBlockingOffload([]string{kv}); got != want {
			t.Fatalf("EnvBlockingOffload(%q) = %q, want %q", kv, got, want)
		}
	}
}
