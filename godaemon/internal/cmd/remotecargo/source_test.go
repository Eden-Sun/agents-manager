package remotecargo

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func mkManifest(entries map[string]sourceEntry) sourceManifest {
	return sourceManifest{Entries: entries}
}

func fileEntry(sum string) sourceEntry {
	return sourceEntry{Kind: 'F', Mode: 0o644, Value: []byte(sum)}
}

func dirEntry() sourceEntry {
	return sourceEntry{Kind: 'D', Mode: 0o755}
}

func TestSourceManifestRoundTripAndRejectsForgedPaths(t *testing.T) {
	t.Parallel()
	m := mkManifest(map[string]sourceEntry{
		".":            dirEntry(),
		"src":          dirEntry(),
		"src/lib.rs":   fileEntry("abc"),
		"link":         {Kind: 'L', Mode: 0o777, Value: []byte("src")},
		"new\nline.rs": fileEntry("n"),
	})
	back, ok := decodeSourceManifest(m.encode())
	if !ok || !back.equal(m) {
		t.Fatalf("round trip failed: ok=%v", ok)
	}
	enc := m.encode()
	if _, ok := decodeSourceManifest(append(slices.Clone(enc), 0)); ok {
		t.Fatal("trailing bytes must be rejected")
	}
	if _, ok := decodeSourceManifest(enc[:len(enc)-1]); ok {
		t.Fatal("truncated manifest must be rejected")
	}
	for _, bad := range []string{"/etc/passwd", "a/../b", ".."} {
		forged := mkManifest(map[string]sourceEntry{bad: fileEntry("x")})
		if _, ok := decodeSourceManifest(forged.encode()); ok {
			t.Fatalf("path %q must be rejected", bad)
		}
	}
	if _, ok := decodeSourceManifest([]byte("NOPE")); ok {
		t.Fatal("bad magic must be rejected")
	}
}

func TestRsyncExclusionsBaseImplicitAndConfigured(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "Cargo.toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("[workspace]\nmembers = []\n[workspace.metadata.agents-manager.remote-cargo]\nexclude = [\"/gen/out\"]\n")
	got, err := rsyncExclusions(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".git", "/target", "/gen/out", "/.claude"}
	if !slices.Equal(got, want) {
		t.Fatalf("exclusions = %v, want %v", got, want)
	}
	for _, bad := range []string{`exclude = ["gen"]`, `exclude = ["/gen/../x"]`, `exclude = ["/target"]`, `exclude = ["/a b"]`, `exclude = [1]`, `exclude = "/x"`} {
		write("[workspace]\n[workspace.metadata.agents-manager.remote-cargo]\n" + bad + "\n")
		if _, err := rsyncExclusions(root); err == nil {
			t.Fatalf("%s must be rejected", bad)
		}
	}
	write("[workspace]\nmembers = []\n")
	if got, _ := rsyncExclusions(root); !slices.Equal(got, []string{".git", "/target", "/.claude"}) {
		t.Fatalf("no configured exclusions = %v", got)
	}
}

func TestExcludedSourcePathKeepsSourceDirsNamedTarget(t *testing.T) {
	t.Parallel()
	ex := []string{".git", "/target", "/gen/out", "/.claude"}
	for rel, want := range map[string]bool{
		"target":          true,
		"target/debug/x":  true,
		"src/target/x.rs": false,
		"a/.git/config":   true,
		"gen/out/x":       true,
		"gen/outside":     false,
		"src/lib.rs":      false,
	} {
		if got := isExcludedSourcePath(rel, ex); got != want {
			t.Fatalf("isExcludedSourcePath(%q) = %v, want %v", rel, got, want)
		}
	}
	if !isImplicitSourceExclusion(".claude/settings.json") || isImplicitSourceExclusion(".claudex") {
		t.Fatal("implicit exclusion must match whole components only")
	}
}

func TestRsyncDestinationBracketsIPv6Hosts(t *testing.T) {
	t.Parallel()
	r := remoteCfg{Host: "fe80::1", User: "bot", SSHPort: 22}
	if got := rsyncDestination(r, "/srv/cache/"); got != "bot@[fe80::1]:/srv/cache/" {
		t.Fatalf("destination = %q", got)
	}
	if got := rsyncDestination(remoteCfg{Host: "local"}, "/srv/cache/"); got != "/srv/cache/" {
		t.Fatalf("local destination = %q", got)
	}
}

func TestSourceChangedDuringSyncRetriesOnlyVanishedFiles(t *testing.T) {
	t.Parallel()
	cases := []struct {
		code   int
		stderr string
		want   bool
	}{
		{24, "", true},
		{23, "rsync: link_stat \"x\" failed: No such file or directory", true},
		{23, "rsync: send_files: permission denied", false},
		{23, "vanished", true},
		{1, "No such file or directory", false},
		{-1, "", false},
	}
	for _, c := range cases {
		if got := sourceChangedDuringSync(c.code, c.stderr); got != c.want {
			t.Fatalf("sourceChangedDuringSync(%d, %q) = %v, want %v", c.code, c.stderr, got, c.want)
		}
	}
}

func inv(t *testing.T, root string, prev *sourceManifest, cur sourceManifest) invalidationReport {
	t.Helper()
	return sourceInvalidationReport(root, prev, cur)
}

func TestInvalidationMissingBaselineIsWorkspace(t *testing.T) {
	t.Parallel()
	r := inv(t, t.TempDir(), nil, mkManifest(map[string]sourceEntry{".": dirEntry()}))
	if r.action != invalidationWorkspace || r.fallback["missing successful baseline"] != 1 {
		t.Fatalf("report = %+v", r)
	}
}

func TestInvalidationRegularFileChangeTouchesOnlyThatFile(t *testing.T) {
	t.Parallel()
	prev := mkManifest(map[string]sourceEntry{".": dirEntry(), "src": dirEntry(), "src/a.txt": fileEntry("1")})
	cur := mkManifest(map[string]sourceEntry{".": dirEntry(), "src": dirEntry(), "src/a.txt": fileEntry("2")})
	r := inv(t, t.TempDir(), &prev, cur)
	if r.action != invalidationFiles || !slices.Equal(r.files(), []string{"src/a.txt"}) || r.safeFileCount != 1 {
		t.Fatalf("report = %+v", r)
	}
	if !strings.Contains(r.diagnostic(), "targeted touch (1 paths; safe regular-file changes (1))") {
		t.Fatalf("diagnostic = %q", r.diagnostic())
	}
}

func TestInvalidationCargoControlChangeIsWorkspace(t *testing.T) {
	t.Parallel()
	prev := mkManifest(map[string]sourceEntry{".": dirEntry(), "Cargo.lock": fileEntry("1")})
	cur := mkManifest(map[string]sourceEntry{".": dirEntry(), "Cargo.lock": fileEntry("2")})
	r := inv(t, t.TempDir(), &prev, cur)
	if r.action != invalidationWorkspace || r.fallback["Cargo control input changed"] != 1 {
		t.Fatalf("report = %+v", r)
	}
}

func TestInvalidationAddedRustSourceTouchesCrateRoots(t *testing.T) {
	t.Parallel()
	prev := mkManifest(map[string]sourceEntry{".": dirEntry(), "app": dirEntry(), "app/Cargo.toml": fileEntry("c"), "app/src": dirEntry(), "app/src/lib.rs": fileEntry("l")})
	cur := mkManifest(map[string]sourceEntry{
		".": dirEntry(), "app": dirEntry(), "app/Cargo.toml": fileEntry("c"), "app/src": dirEntry(), "app/src/lib.rs": fileEntry("l"),
		"app/src/new.rs": fileEntry("n"),
	})
	r := inv(t, t.TempDir(), &prev, cur)
	if r.action != invalidationFiles || !slices.Equal(r.files(), []string{"app/src/lib.rs", "app/src/new.rs"}) {
		t.Fatalf("report = %+v files=%v", r, r.files())
	}
}

func TestInvalidationAddedFileOutsideCrateLayoutFallsBack(t *testing.T) {
	t.Parallel()
	prev := mkManifest(map[string]sourceEntry{".": dirEntry()})
	cur := mkManifest(map[string]sourceEntry{".": dirEntry(), "notes.txt": fileEntry("n")})
	r := inv(t, t.TempDir(), &prev, cur)
	if r.action != invalidationWorkspace || r.fallback["file added"] != 1 {
		t.Fatalf("report = %+v", r)
	}
}

func TestInvalidationDirectorySymlinkAndTypeChangeFallBack(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	prev := mkManifest(map[string]sourceEntry{".": dirEntry(), "x": fileEntry("1")})
	cur := mkManifest(map[string]sourceEntry{".": dirEntry(), "x": dirEntry(), "link": {Kind: 'L', Mode: 0o777, Value: []byte("real")}})
	r := inv(t, root, &prev, cur)
	if r.action != invalidationWorkspace || r.fallback["file type changed"] != 1 || r.fallback["directory symlink"] != 1 {
		t.Fatalf("report = %+v", r)
	}
}

const testEmbedSource = `#[cfg(feature = "embed-ui")]
#[derive(rust_embed::Embed)]
#[folder = "../../web/dist"]
#[allow_missing = true]
struct WebAssets;
`

func installEmbedAnchor(t *testing.T, root, body string) {
	t.Helper()
	dir := filepath.Join(root, "crates/am-base/src")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets.rs"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidationWebDistStructureUsesVerifiedAnchor(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	installEmbedAnchor(t, root, "use axum::http::{header, StatusCode, Uri};\n\n"+testEmbedSource)
	prev := mkManifest(map[string]sourceEntry{".": dirEntry(), "web": dirEntry(), "web/dist": dirEntry(), "web/dist/old.js": fileEntry("1")})
	cur := mkManifest(map[string]sourceEntry{".": dirEntry(), "web": dirEntry(), "web/dist": dirEntry(), "web/dist/new.js": fileEntry("2")})
	r := inv(t, root, &prev, cur)
	if r.action != invalidationFiles || !slices.Equal(r.files(), []string{"crates/am-base/src/assets.rs"}) {
		t.Fatalf("report = %+v files=%v", r, r.files())
	}
	if r.targeted["embedded UI entry added"] != 1 || r.targeted["embedded UI entry removed"] != 1 {
		t.Fatalf("targeted = %v", r.targeted)
	}
}

func TestInvalidationWebDistWithoutVerifiedAnchorFallsBack(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	installEmbedAnchor(t, root, "// "+testEmbedSource)
	prev := mkManifest(map[string]sourceEntry{".": dirEntry()})
	cur := mkManifest(map[string]sourceEntry{".": dirEntry(), "web": dirEntry(), "web/dist": dirEntry(), "web/dist/a.js": fileEntry("1")})
	r := inv(t, root, &prev, cur)
	if r.action != invalidationWorkspace || r.fallback["file added"] != 1 {
		t.Fatalf("report = %+v", r)
	}
	if r.targeted["embedded UI entry added"] != 0 {
		t.Fatalf("unverified anchor must not be targeted: %v", r.targeted)
	}
}

func TestInvalidationRemovedWebDistFileWithNonWebRemovalIsWorkspace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	installEmbedAnchor(t, root, testEmbedSource)
	prev := mkManifest(map[string]sourceEntry{
		".": dirEntry(), "web": dirEntry(), "web/dist": dirEntry(), "web/dist/a.js": fileEntry("1"), "src": dirEntry(), "src/gone.rs": fileEntry("g"),
	})
	cur := mkManifest(map[string]sourceEntry{".": dirEntry(), "web": dirEntry(), "web/dist": dirEntry(), "src": dirEntry()})
	r := inv(t, root, &prev, cur)
	if r.action != invalidationWorkspace || r.fallback["non-web regular files removed with embedded UI structure change"] != 1 {
		t.Fatalf("report = %+v", r)
	}
}

func TestEmbedAnchorMustBeRegularAndExact(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, ok := verifiedWebDistEmbedAnchor(root); ok {
		t.Fatal("missing anchor must not verify")
	}
	installEmbedAnchor(t, root, strings.Replace(testEmbedSource, `#[folder = "../../web/dist"]`, `#[folder = "../../other"]`, 1))
	if _, ok := verifiedWebDistEmbedAnchor(root); ok {
		t.Fatal("wrong folder must not verify")
	}
	installEmbedAnchor(t, root, testEmbedSource)
	if p, ok := verifiedWebDistEmbedAnchor(root); !ok || p != webDistEmbedAnchor {
		t.Fatalf("verified = %q, %v", p, ok)
	}
}

func TestSafeSourcePathRejectsEscapes(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"", "/abs", "../x", "a/../b", "bad\x00name"} {
		if safeSourcePath(bad) {
			t.Fatalf("%q must be unsafe", bad)
		}
	}
	if !safeSourcePath("src/lib.rs") {
		t.Fatal("ordinary path must be safe")
	}
}
