package remotecargo

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestMissingOrDisabledConfigStaysLocalSilently(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	d := decide(filepath.Join(t.TempDir(), "missing.toml"), []string{"test"}, nil, EngineCargo, &stderr)
	if !d.Local || d.Reason != "" {
		t.Fatalf("missing config = %+v", d)
	}
	d = decide(writeConfig(t, "[build.remote]\nenabled = false\n"), []string{"test"}, nil, EngineCargo, &stderr)
	if !d.Local || d.Reason != "" {
		t.Fatalf("disabled config = %+v", d)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestTargetsExpandHostsWithInheritance(t *testing.T) {
	t.Parallel()
	cfg := writeConfig(t, `[build.remote]
enabled = true
host = "build-a"
user = "builder"
cargo_jobs = 6

[[build.remote.hosts]]
host = "build-b"
user = "ci"
ssh_port = 2222

[[build.remote.hosts]]
enabled = false
host = "build-c"
user = "off"
`)
	var stderr bytes.Buffer
	d := decide(cfg, []string{"test"}, nil, EngineCargo, &stderr)
	if d.Local {
		t.Fatalf("decision = %+v", d)
	}
	var labels []string
	for _, h := range d.Hosts {
		labels = append(labels, h.targetLabel())
	}
	if got := strings.Join(labels, " "); got != "builder@build-a:22 ci@build-b:2222" {
		t.Fatalf("labels = %q", got)
	}
	if d.Hosts[1].CargoJobs != 6 {
		t.Fatalf("second host must inherit cargo_jobs, got %d", d.Hosts[1].CargoJobs)
	}
}

func TestInvalidHostIsSkippedWithWarning(t *testing.T) {
	t.Parallel()
	cfg := writeConfig(t, `[build.remote]
enabled = true
host = "bad host"
user = "builder"

[[build.remote.hosts]]
host = "good-host"
user = "builder"
`)
	var stderr bytes.Buffer
	d := decide(cfg, []string{"test"}, nil, EngineCargo, &stderr)
	if d.Local || len(d.Hosts) != 1 || d.Hosts[0].Host != "good-host" {
		t.Fatalf("decision = %+v", d)
	}
	if !strings.Contains(stderr.String(), "⚠️ 設定檔 [build.remote] 的 bad host 不合法") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestAllHostsInvalidFallsBackWithReason(t *testing.T) {
	t.Parallel()
	cfg := writeConfig(t, "[build.remote]\nenabled = true\nhost = \"x\"\nuser = \"\"\n")
	d := decide(cfg, []string{"test"}, nil, EngineCargo, &bytes.Buffer{})
	if !d.Local || !strings.Contains(d.Reason, "host／user 是空的") {
		t.Fatalf("decision = %+v", d)
	}
}

func TestBlockingEnvForcesLocalWithReason(t *testing.T) {
	t.Parallel()
	cfg := writeConfig(t, "[build.remote]\nenabled = true\nhost = \"h\"\nuser = \"u\"\n")
	d := decide(cfg, []string{"clippy"}, []string{"RUSTFLAGS=-D warnings"}, EngineCargo, &bytes.Buffer{})
	if !d.Local || d.Reason != "本機設了 RUSTFLAGS，遠端看不到它，結果會跟本機不一致" {
		t.Fatalf("decision = %+v", d)
	}
}

func TestParseErrorFallsBackWithReason(t *testing.T) {
	t.Parallel()
	d := decide(writeConfig(t, "[build.remote\n"), []string{"test"}, nil, EngineCargo, &bytes.Buffer{})
	if !d.Local || !strings.HasPrefix(d.Reason, "設定檔 ") || !strings.Contains(d.Reason, "解析失敗") {
		t.Fatalf("decision = %+v", d)
	}
}

func TestOnlyHostSelectsByLabel(t *testing.T) {
	t.Parallel()
	hosts := []remoteCfg{{Host: "a", User: "u", SSHPort: 22}, {Host: "b", User: "u", SSHPort: 22}}
	got, ok := onlyHost(hosts, "u@b:22", true)
	if !ok || len(got) != 1 || got[0].Host != "b" {
		t.Fatalf("onlyHost = %v %v", got, ok)
	}
	if _, ok := onlyHost(hosts, "u@c:22", true); ok {
		t.Fatal("unknown host must not match")
	}
	if all, ok := onlyHost(hosts, "", false); !ok || len(all) != 2 {
		t.Fatal("no --host must keep every host")
	}
}
