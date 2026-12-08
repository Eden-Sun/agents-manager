package remotecargo

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseArgsSplitsCargoArgs(t *testing.T) {
	t.Parallel()
	opts, err := parseArgs([]string{"--config", "c.toml", "--", "test"})
	if err != nil || !opts.hasConfig || !reflect.DeepEqual(opts.cargoArgs, []string{"test"}) {
		t.Fatalf("opts=%+v err=%v", opts, err)
	}
	opts, err = parseArgs([]string{"--config=c.toml", "--engine", "blaze", "test", "--release"})
	if err != nil || opts.engine != EngineBlaze || !reflect.DeepEqual(opts.cargoArgs, []string{"test", "--release"}) {
		t.Fatalf("opts=%+v err=%v", opts, err)
	}
}

func TestParseArgsRejectsBadInput(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"test"},
		{"--config", "c.toml", "--bogus", "x"},
		{"--config", "c.toml", "-q", "test"},
		{"--config", "c.toml", "--engine", "gcc", "test"},
		{"--config"},
	} {
		if _, err := parseArgs(args); err == nil {
			t.Fatalf("parseArgs(%v) must fail", args)
		}
	}
}

func TestRunListHostsPrintsConfiguredTargets(t *testing.T) {
	t.Parallel()
	cfg := writeConfig(t, "[build.remote]\nenabled = true\nhost = \"build-host\"\nuser = \"builder\"\n")
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"--config", cfg, "--list-hosts"}, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "builder@build-host:22\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestRunBlazeUnsafeArgsFailClosed(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := Run([]string{"--config", "/missing.toml", "--engine", "blaze", "--", "clippy"}, nil, &stdout, &stderr)
	if code != exitEngineNotEnabled || !strings.Contains(stderr.String(), blazeArgsUnsupportedMessage) {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
}

func TestRunDisabledConfigDeclinesLocally(t *testing.T) {
	t.Parallel()
	cfg := writeConfig(t, "[build.remote]\nenabled = false\n")
	var stderr bytes.Buffer
	if code := Run([]string{"--config", cfg, "--", "test"}, nil, &bytes.Buffer{}, &stderr); code != exitRunLocally {
		t.Fatalf("exit = %d, want 125", code)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunEnabledWithoutHostDeclinesWithReason(t *testing.T) {
	t.Parallel()
	cfg := writeConfig(t, "[build.remote]\nenabled = true\n")
	var stderr bytes.Buffer
	if code := Run([]string{"--config", cfg, "--", "test"}, nil, &bytes.Buffer{}, &stderr); code != exitRunLocally {
		t.Fatalf("exit = %d, want 125", code)
	}
	if !strings.Contains(stderr.String(), "host／user 是空的") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRunUnknownHostPinDeclinesBeforeAnyConnection(t *testing.T) {
	t.Parallel()
	cfg := writeConfig(t, "[build.remote]\nenabled = true\nhost = \"build-host\"\nuser = \"builder\"\n")
	var stderr bytes.Buffer
	if code := Run([]string{"--config", cfg, "--host", "other@nowhere:22", "--", "test"}, nil, &bytes.Buffer{}, &stderr); code != exitRunLocally {
		t.Fatalf("exit = %d, want 125", code)
	}
	if !strings.Contains(stderr.String(), "沒有建置主機 other@nowhere:22") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestResolveDataDirPrefersFlagThenServerSettingThenConfigDir(t *testing.T) {
	t.Parallel()
	cfgDir := t.TempDir()
	cfg := filepath.Join(cfgDir, "config.toml")
	if got, err := resolveDataDir(cfg, "/explicit", true); err != nil || got != "/explicit" {
		t.Fatalf("flag = %q, %v", got, err)
	}
	if got, err := resolveDataDir(cfg, "", false); err != nil || got != cfgDir {
		t.Fatalf("config dir = %q, %v", got, err)
	}
	if err := os.WriteFile(cfg, []byte("[server]\ndata_dir = \"state\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveDataDir(cfg, "", false); err != nil || got != filepath.Join(cfgDir, "state") {
		t.Fatalf("server setting = %q, %v", got, err)
	}
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
