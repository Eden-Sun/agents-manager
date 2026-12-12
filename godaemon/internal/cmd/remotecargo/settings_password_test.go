package remotecargo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtraBuildHostsNeverGetThePrimaryPasswordEvenWithTheirOwnUser(t *testing.T) {
	dir := t.TempDir()
	raw := "[build.remote]\nenabled = true\nhost = \"builder\"\nuser = \"ci\"\n" +
		"[[build.remote.hosts]]\nhost = \"second\"\nuser = \"ci2\"\n" +
		"[[build.remote.hosts]]\nhost = \"third\"\n"
	b, err := ParseBuildRemote([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	targets := b.Targets()
	if len(targets) != 3 {
		t.Fatalf("targets = %d, want 3", len(targets))
	}
	if err := os.WriteFile(filepath.Join(dir, passwordFileName), []byte(targets[0].PasswordRecord("first-pw\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := targets[0].Secret(dir, os.ReadFile); got != "first-pw" || !ok || err != nil {
		t.Fatalf("first host secret = (%q, %t, %v), want the legacy file's password", got, ok, err)
	}
	for _, extra := range targets[1:] {
		if got, ok, err := extra.Secret(dir, os.ReadFile); got != "" || ok || err != nil {
			t.Fatalf("%s secret = (%q, %t, %v), want no password", extra.Label(), got, ok, err)
		}
	}
	var cfgs []remoteCfg
	for _, tg := range targets {
		cfgs = append(cfgs, tg.r)
	}
	usable, skipped := usableTargets(cfgs)
	if len(usable) != 2 || len(skipped) != 1 || !strings.Contains(skipped[0], "third") || !strings.Contains(skipped[0], "host／user 是空的") {
		t.Fatalf("usable = %d, skipped = %v; want the no-user extra host skipped", len(usable), skipped)
	}
}

func TestUnboundBuildPasswordIsNotSelected(t *testing.T) {
	for _, suffix := range []string{"", ".0123456789abcdef"} {
		t.Run("file"+suffix, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, passwordFileName+suffix), []byte("FAKE_UNBOUND_PASSWORD\n"), 0600); err != nil {
				t.Fatal(err)
			}
			raw := "[build.remote]\nenabled = true\nhost = \"builder\"\nuser = \"ci\"\n"
			if suffix != "" {
				raw += "password_id = \"" + suffix[1:] + "\"\n"
			}
			b, err := ParseBuildRemote([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			target := b.Targets()[0]
			if got, ok, err := target.Secret(dir, os.ReadFile); err != nil || ok || got != "" {
				t.Error("unexpected secret for unbound file")
			}
			if strings.Contains(describeAuth(target.r, dir), "裡的密碼檔") {
				t.Error("unexpected password authentication")
			}
		})
	}
}
