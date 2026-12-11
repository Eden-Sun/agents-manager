//go:build unix

package remotecargo

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSlotCountsOnTheLocalRunnerCountsHeldLocks(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{".slots", ".queue"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".slots", "0"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := ParseBuildRemote([]byte("[build.remote]\nenabled = true\nhost = \"local\"\nremote_root = \"" + root + "//\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	ts := b.Targets()
	if len(ts) != 1 || !ts[0].IsLocal() || ts[0].Label() != "local" {
		t.Fatal(ts)
	}
	if a, w, err := SlotCounts(ts[0], t.TempDir(), 5*time.Second); err != nil || a != 0 || w != 0 {
		t.Fatal("an unlocked slot file is free", a, w, err)
	}
	f, err := os.Open(filepath.Join(root, ".slots", "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := lockFile(f, lockEX); err != nil {
		t.Fatal(err)
	}
	if a, w, err := SlotCounts(ts[0], t.TempDir(), 5*time.Second); err != nil || a != 1 || w != 0 {
		t.Fatal("a held slot lock is one running build", a, w, err)
	}
}

func TestReadHealthFallsBackToTheLegacyFileOnlyForTheSameTarget(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, legacyHealthFile), []byte(`{"reachable":true,"checked_at":"x","target":"u@h:22"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if h, ok := ReadHealth(dir, "u@h:22"); !ok || !h.Reachable {
		t.Fatal(h, ok)
	}
	if _, ok := ReadHealth(dir, "u@other:22"); ok {
		t.Fatal("another target's legacy record is not this one's")
	}
	if err := recordHealth(dir, health{Reachable: false, CheckedAt: "y", Target: "u@h:22"}); err != nil {
		t.Fatal(err)
	}
	if h, ok := ReadHealth(dir, "u@h:22"); !ok || h.Reachable {
		t.Fatal("the per-target file wins", h, ok)
	}
}

func TestAHealthFileMissingARequiredFieldFallsBackToTheLegacyFile(t *testing.T) {
	dir := t.TempDir()
	target := "u@h:22"
	for _, partial := range []string{`{"target":"u@h:22"}`, `{"target":"u@h:22","reachable":true}`, `{"target":"u@h:22","checked_at":"x"}`, `{"reachable":true,"checked_at":"x"}`} {
		if err := os.WriteFile(healthTargetPath(dir, target), []byte(partial), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(dir, legacyHealthFile))
		if h, ok := ReadHealth(dir, target); ok {
			t.Fatalf("%s alone is unknown, got %+v", partial, h)
		}
		if err := os.WriteFile(filepath.Join(dir, legacyHealthFile), []byte(`{"reachable":true,"checked_at":"legacy","target":"u@h:22"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if h, ok := ReadHealth(dir, target); !ok || !h.Reachable || h.CheckedAt != "legacy" {
			t.Fatalf("%s falls back to the legacy file, got %+v %v", partial, h, ok)
		}
	}
}

func TestAHealthFileSerdeRejectsFallsBackToTheLegacyFile(t *testing.T) {
	dir := t.TempDir()
	target := "u@h:22"
	if err := os.WriteFile(filepath.Join(dir, legacyHealthFile), []byte(`{"reachable":false,"checked_at":"legacy","target":"u@h:22"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"target":"u@h:22","reachable":false,"reachable":true,"checked_at":"new"}`,
		"{\"target\":\"u@h:22\",\"reachable\":true,\"checked_at\":\"new\",\"reason\":\"a\xffb\"}",
		`{"target":"u@h:22","reachable":true,"checked_at":"new","reason":"\ud800"}`,
		`{"target":"u@h:22","reachable":null,"checked_at":"new"}`,
		`{"Target":"u@h:22","reachable":true,"checked_at":"new"}`,
		`{"target":"u@h:22","reachable":true,"checked_at":"new"} {}`,
	} {
		if err := os.WriteFile(healthTargetPath(dir, target), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if h, ok := ReadHealth(dir, target); !ok || h.Reachable || h.CheckedAt != "legacy" {
			t.Errorf("%q is unreadable to serde and falls back to the legacy file, got %+v %v", bad, h, ok)
		}
	}
	for _, good := range []string{
		`{"target":"u@h:22","reachable":true,"checked_at":"new","reason":null}`,
		`{"target":"u@h:22","reachable":true,"checked_at":"new","extra":1,"extra":2,"Reason":"x"}`,
	} {
		if err := os.WriteFile(healthTargetPath(dir, target), []byte(good), 0o600); err != nil {
			t.Fatal(err)
		}
		if h, ok := ReadHealth(dir, target); !ok || !h.Reachable || h.CheckedAt != "new" || h.Reason != nil {
			t.Errorf("%q is read like serde, got %+v %v", good, h, ok)
		}
	}
}
