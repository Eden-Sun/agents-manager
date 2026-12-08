package remotecargo

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInvalidationOnlyNarrowsSafeRegularFileChanges(t *testing.T) {
	t.Parallel()
	root := "/workspace"
	prev := mkManifest(map[string]sourceEntry{"Cargo.toml": fileEntry("manifest"), "src/lib.rs": fileEntry("old"), "src/other.rs": fileEntry("same")})
	cur := mkManifest(map[string]sourceEntry{"Cargo.toml": fileEntry("manifest"), "src/lib.rs": fileEntry("new"), "src/other.rs": fileEntry("same")})
	if r := inv(t, root, &prev, cur); r.action != invalidationFiles || !slices.Equal(r.files(), []string{"src/lib.rs"}) {
		t.Fatalf("content change: %+v", r)
	}
	if r := inv(t, root, &prev, prev); r.action != invalidationUnchanged {
		t.Fatalf("unchanged tree must keep the hot target: %+v", r)
	}
	modeChanged := mkManifest(map[string]sourceEntry{"Cargo.toml": fileEntry("manifest"), "src/lib.rs": {Kind: 'F', Mode: 0o755, Value: []byte("old")}, "src/other.rs": fileEntry("same")})
	if r := inv(t, root, &prev, modeChanged); r.action != invalidationFiles || !slices.Equal(r.files(), []string{"src/lib.rs"}) {
		t.Fatalf("permission-only change: %+v", r)
	}

	for _, path := range []string{"Cargo.toml", "Cargo.lock", "build.rs", ".cargo/config.toml", "rust-toolchain", "rust-toolchain.toml", "crates/core/Cargo.toml", "crates/core/build.rs", "crates/core/rust-toolchain.toml"} {
		before := mkManifest(map[string]sourceEntry{path: fileEntry("old")})
		after := mkManifest(map[string]sourceEntry{path: fileEntry("new")})
		if r := inv(t, root, &before, after); r.action != invalidationWorkspace {
			t.Fatalf("Cargo control input %q changed must invalidate the workspace: %+v", path, r)
		}
		added := mkManifest(map[string]sourceEntry{path: fileEntry("new")})
		removed := mkManifest(map[string]sourceEntry{})
		if r := inv(t, root, &removed, added); r.action != invalidationWorkspace {
			t.Fatalf("adding %q must invalidate the workspace: %+v", path, r)
		}
		if r := inv(t, root, &added, removed); r.action != invalidationWorkspace {
			t.Fatalf("removing %q must invalidate the workspace: %+v", path, r)
		}
	}

	before := mkManifest(map[string]sourceEntry{"src": dirEntry(), "src/lib.rs": fileEntry("old"), "src/removed.rs": fileEntry("old")})
	addedAndRemoved := mkManifest(map[string]sourceEntry{"src": dirEntry(), "src/lib.rs": fileEntry("old"), "src/new.txt": fileEntry("new")})
	directoryChanged := mkManifest(map[string]sourceEntry{"src": dirEntry(), "src/new-dir": dirEntry()})
	typeChanged := mkManifest(map[string]sourceEntry{"src": dirEntry(), "src/lib.rs": {Kind: 'L', Mode: 0o777, Value: []byte("target.rs")}})
	if r := inv(t, root, &before, addedAndRemoved); r.action != invalidationWorkspace {
		t.Fatalf("non-Rust additions may change compile-time listings: %+v", r)
	}
	if r := inv(t, root, &before, directoryChanged); r.action != invalidationFiles || !slices.Equal(r.files(), []string{"src"}) {
		t.Fatalf("empty directory add touches nothing, removals touch the surviving parent: %+v", r)
	}
	if r := inv(t, root, &before, typeChanged); r.action != invalidationWorkspace {
		t.Fatalf("type change must invalidate the workspace: %+v", r)
	}
	if r := inv(t, root, nil, before); r.action != invalidationWorkspace {
		t.Fatalf("missing baseline must invalidate the workspace: %+v", r)
	}

	existingModulePair := mkManifest(map[string]sourceEntry{"src": dirEntry(), "src/lib.rs": fileEntry("mod foo;"), "src/foo": dirEntry(), "src/foo/mod.rs": fileEntry("")})
	ambiguousModule := mkManifest(map[string]sourceEntry{"src": dirEntry(), "src/lib.rs": fileEntry("mod foo;"), "src/foo": dirEntry(), "src/foo/mod.rs": fileEntry(""), "src/foo.rs": fileEntry("")})
	report := inv(t, root, &existingModulePair, ambiguousModule)
	if report.action != invalidationWorkspace || report.fallback["file added"] != 1 {
		t.Fatalf("ambiguous module candidate cannot be narrowed: %+v", report)
	}

	inCrate := func(extra map[string]sourceEntry) sourceManifest {
		entries := map[string]sourceEntry{
			"crates/core": dirEntry(), "crates/core/Cargo.toml": fileEntry("[package]"), "crates/core/src": dirEntry(),
			"crates/core/src/lib.rs": fileEntry("mod foo;"), "crates/core/src/foo": dirEntry(), "crates/core/src/foo/mod.rs": fileEntry(""),
			"crates/other": dirEntry(), "crates/other/Cargo.toml": fileEntry("[package]"), "crates/other/src": dirEntry(),
			"crates/other/src/main.rs": fileEntry(""),
		}
		for k, v := range extra {
			entries[k] = v
		}
		return mkManifest(entries)
	}
	report = inv(t, root, ptr(inCrate(nil)), inCrate(map[string]sourceEntry{"crates/core/src/foo.rs": fileEntry("")}))
	if !slices.Equal(report.files(), []string{"crates/core/src/foo.rs", "crates/core/src/lib.rs"}) {
		t.Fatalf("only the owning crate recompiles: %v (%+v)", report.files(), report)
	}
	if report.targeted["Rust source added"] != 1 {
		t.Fatalf("targeted = %v", report.targeted)
	}
	report = inv(t, root, ptr(inCrate(nil)), inCrate(map[string]sourceEntry{
		"crates/core/tests": dirEntry(), "crates/core/tests/new_case.rs": fileEntry(""),
	}))
	if !slices.Equal(report.files(), []string{"crates/core/src/lib.rs", "crates/core/tests/new_case.rs"}) {
		t.Fatalf("a new test file stays narrowed to its crate: %v", report.files())
	}
}

func ptr[T any](v T) *T { return &v }

func TestWorkspaceRootPermissionChangesAreManifestInputs(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "source")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := scanSourceManifest(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o750); err != nil {
		t.Fatal(err)
	}
	after, err := scanSourceManifest(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := inv(t, root, &before, after); r.action != invalidationWorkspace {
		t.Fatalf("root chmod must invalidate the workspace: %+v", r)
	}
}

func TestSourceManifestReportContainsOnlyCategoriesAndCounts(t *testing.T) {
	t.Parallel()
	root := "/workspace"
	before := mkManifest(map[string]sourceEntry{"src": dirEntry(), "src/lib.rs": fileEntry("old"), "src/removed-dir": dirEntry(), "Cargo.toml": fileEntry("old")})
	after := mkManifest(map[string]sourceEntry{"src": dirEntry(), "src/added-dir": dirEntry(), "src/lib.rs": fileEntry("new"), "Cargo.toml": fileEntry("new")})
	report := inv(t, root, &before, after)
	if report.action != invalidationWorkspace || report.safeFileCount != 1 {
		t.Fatalf("report = %+v", report)
	}
	if report.targeted["directory added"] != 1 {
		t.Fatalf("targeted = %v", report.targeted)
	}
	if _, ok := report.fallback["added directory"]; ok {
		t.Fatal("added directory must not be a fallback")
	}
	if report.fallback["removed directory"] != 1 || report.fallback["Cargo control input changed"] != 1 {
		t.Fatalf("fallback = %v", report.fallback)
	}
	diag := report.diagnostic()
	for _, want := range []string{"removed directory (1)", "targeted categories: directory added (1)", "1 safe regular-file changes"} {
		if !strings.Contains(diag, want) {
			t.Fatalf("diagnostic %q misses %q", diag, want)
		}
	}
	for _, leak := range []string{"src/lib.rs", "Cargo.toml", "old"} {
		if strings.Contains(diag, leak) {
			t.Fatalf("diagnostic leaks %q: %q", leak, diag)
		}
	}
	added := inv(t, root, ptr(mkManifest(map[string]sourceEntry{})), mkManifest(map[string]sourceEntry{"rust-toolchain.toml": fileEntry("stable")}))
	if added.fallback["Cargo control input added"] != 1 {
		t.Fatalf("added control input = %v", added.fallback)
	}
}

func TestWebDistStructuralChangesUseVerifiedEmbedAnchorAndUnionSafeFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	installEmbedAnchor(t, root, testEmbedSource)
	anchor := map[string]sourceEntry{webDistEmbedAnchor: fileEntry(testEmbedSource)}
	before := mkManifest(merge(anchor, map[string]sourceEntry{"web": dirEntry(), "src/lib.rs": fileEntry("old")}))
	after := mkManifest(merge(anchor, map[string]sourceEntry{
		"web": dirEntry(), "web/dist": dirEntry(), "web/dist/index.html": fileEntry("stub"),
		"web/dist/assets": dirEntry(), "web/dist/assets/new-hash.js": fileEntry("new frontend"), "src/lib.rs": fileEntry("new"),
	}))
	report := inv(t, root, &before, after)
	if report.action != invalidationFiles || !slices.Equal(report.files(), []string{webDistEmbedAnchor, "src/lib.rs"}) {
		t.Fatalf("new web output must touch the embed consumer and union safe changes: %+v files=%v", report, report.files())
	}
	diag := report.diagnostic()
	if !strings.Contains(diag, "embedded UI entry added (4)") || !strings.Contains(diag, "safe regular-file changes (1)") {
		t.Fatalf("diagnostic = %q", diag)
	}
	for _, leak := range []string{webDistEmbedAnchor, "src/lib.rs", "new frontend"} {
		if strings.Contains(diag, leak) {
			t.Fatalf("diagnostic leaks %q", leak)
		}
	}
	removed := mkManifest(merge(anchor, map[string]sourceEntry{"web": dirEntry(), "src/lib.rs": fileEntry("newer")}))
	if r := inv(t, root, &after, removed); r.action != invalidationFiles || !slices.Equal(r.files(), []string{webDistEmbedAnchor, "src/lib.rs"}) {
		t.Fatalf("removing web output must rebuild the consumer and union safe changes: %+v", r)
	}
}

func merge(a, b map[string]sourceEntry) map[string]sourceEntry {
	out := map[string]sourceEntry{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func TestWebDistStructuralChangesRequireARegularVerifiedAnchor(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "source")
	before := mkManifest(map[string]sourceEntry{"web": dirEntry(), "web/dist": dirEntry()})
	after := mkManifest(map[string]sourceEntry{"web": dirEntry(), "web/dist": dirEntry(), "web/dist/index.html": fileEntry("new")})
	removedBefore := mkManifest(map[string]sourceEntry{"web": dirEntry(), "web/dist": dirEntry(), "web/dist/assets": dirEntry(), "web/dist/assets/old.js": fileEntry("old asset")})
	removedAfter := mkManifest(map[string]sourceEntry{"web": dirEntry(), "web/dist": dirEntry(), "web/dist/assets": dirEntry()})
	if r := inv(t, root, &before, after); r.action != invalidationWorkspace {
		t.Fatalf("missing anchor cannot specialize a generic workspace: %+v", r)
	}
	if r := inv(t, root, &removedBefore, removedAfter); r.action != invalidationWorkspace {
		t.Fatalf("missing anchor cannot narrow an asset removal: %+v", r)
	}

	installEmbedAnchor(t, root, strings.Replace(testEmbedSource, `#[folder = "../../web/dist"]`, `#[folder = "../../web/other"]`, 1))
	if r := inv(t, root, &before, after); r.action != invalidationWorkspace {
		t.Fatalf("anchor for another folder cannot specialize web/dist: %+v", r)
	}
	if r := inv(t, root, &removedBefore, removedAfter); r.action != invalidationWorkspace {
		t.Fatalf("wrong-folder anchor cannot narrow an asset removal: %+v", r)
	}

	target := filepath.Join(base, "embed-anchor-target.rs")
	if err := os.WriteFile(target, []byte(testEmbedSource), 0o644); err != nil {
		t.Fatal(err)
	}
	anchorPath := filepath.Join(root, webDistEmbedAnchor)
	if err := os.Remove(anchorPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, anchorPath); err != nil {
		t.Fatal(err)
	}
	if r := inv(t, root, &before, after); r.action != invalidationWorkspace {
		t.Fatalf("symlink anchor is not trusted: %+v", r)
	}
	if r := inv(t, root, &removedBefore, removedAfter); r.action != invalidationWorkspace {
		t.Fatalf("symlink anchor cannot narrow an asset removal: %+v", r)
	}
	if r := inv(t, root, nil, after); r.action != invalidationWorkspace {
		t.Fatalf("missing baseline stays a full-workspace fallback: %+v", r)
	}
}

func TestWebDistFakeCommentAndRawStringAnchorBlocksFallBack(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	before := mkManifest(map[string]sourceEntry{"web": dirEntry()})
	after := mkManifest(map[string]sourceEntry{"web": dirEntry(), "web/dist": dirEntry(), "web/dist/index.html": fileEntry("stub")})
	fake := strings.Join(webDistEmbedDeclaration, "\n")
	installEmbedAnchor(t, root, "/*\n"+fake+"\n*/\n")
	if r := inv(t, root, &before, after); r.action != invalidationWorkspace {
		t.Fatalf("declaration-shaped block comment is not a RustEmbed consumer: %+v", r)
	}
	installEmbedAnchor(t, root, "const FAKE: &str = r#\""+fake+"\"#;\n")
	if r := inv(t, root, &before, after); r.action != invalidationWorkspace {
		t.Fatalf("declaration-shaped raw string is not a RustEmbed consumer: %+v", r)
	}
}

func TestWebDistStructureMixedWithNonWebRegularFileRemovalIsWorkspace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	installEmbedAnchor(t, root, testEmbedSource)
	common := func(extra map[string]sourceEntry) map[string]sourceEntry {
		base := map[string]sourceEntry{
			webDistEmbedAnchor: fileEntry(testEmbedSource), "src": dirEntry(), "web": dirEntry(), "web/dist": dirEntry(),
			"web/dist/index.html": fileEntry("index"),
		}
		return merge(base, extra)
	}
	before := mkManifest(common(map[string]sourceEntry{"src/removed.rs": fileEntry("old")}))
	removedOnly := mkManifest(common(nil))
	if r := inv(t, root, &before, removedOnly); r.action != invalidationFiles || !slices.Equal(r.files(), []string{"src"}) {
		t.Fatalf("ordinary non-web deletion keeps its parent touch: %+v", r)
	}
	addedAndRemoved := mkManifest(common(map[string]sourceEntry{"web/dist/assets": dirEntry(), "web/dist/assets/new-hash.js": fileEntry("new")}))
	if r := inv(t, root, &before, addedAndRemoved); r.action != invalidationWorkspace {
		t.Fatalf("a non-web deletion is not unioned with web structure changes: %+v", r)
	}
	contentOnly := mkManifest(merge(common(nil), map[string]sourceEntry{"web/dist/index.html": fileEntry("updated index"), "src/removed.rs": fileEntry("old")}))
	if r := inv(t, root, &before, contentOnly); r.action != invalidationFiles || !slices.Equal(r.files(), []string{"web/dist/index.html"}) {
		t.Fatalf("content-only web change is not embed structure: %+v", r)
	}
}

func TestWebDistChangesDoNotMaskOtherStructuralControlSymlinkOrUnsafeChanges(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	installEmbedAnchor(t, root, testEmbedSource)
	common := merge(map[string]sourceEntry{
		webDistEmbedAnchor: fileEntry(testEmbedSource), "web": dirEntry(), "web/dist": dirEntry(), "src": dirEntry(), "src/lib.rs": fileEntry("same"),
	}, nil)
	before := mkManifest(merge(common, map[string]sourceEntry{"web/dist/index.html": fileEntry("index")}))
	webAdd := map[string]sourceEntry{"web/dist/assets": dirEntry(), "web/dist/assets/new-hash.js": fileEntry("asset")}

	for _, extra := range []map[string]sourceEntry{
		{"crates/other.txt": fileEntry("asset")},
		{"Cargo.lock": fileEntry("lock")},
		{"web/dist/../outside": fileEntry("unsafe")},
	} {
		cur := mkManifest(merge(merge(before.Entries, webAdd), extra))
		if r := inv(t, root, &before, cur); r.action != invalidationWorkspace {
			t.Fatalf("web/dist additions cannot hide non-web structural, Cargo control, or unsafe changes: %+v", r)
		}
	}

	beforeWithRemovedInputs := mkManifest(merge(common, map[string]sourceEntry{
		"web/dist/index.html": fileEntry("index"), "crates/other": dirEntry(), "Cargo.lock": fileEntry("lock"),
	}))
	webOnlyAdded := mkManifest(merge(common, merge(map[string]sourceEntry{"web/dist/index.html": fileEntry("index")}, webAdd)))
	if r := inv(t, root, &beforeWithRemovedInputs, webOnlyAdded); r.action != invalidationWorkspace {
		t.Fatalf("web/dist changes cannot hide non-web structural or Cargo control removals: %+v", r)
	}

	typeChanged := mkManifest(merge(common, merge(map[string]sourceEntry{"web/dist/index.html": dirEntry()}, webAdd)))
	if r := inv(t, root, &before, typeChanged); r.action != invalidationWorkspace {
		t.Fatalf("a web/dist type transition remains global: %+v", r)
	}

	if err := os.MkdirAll(filepath.Join(root, "web", "dist", "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "web", "dist", "assets", "target.js"), []byte("target"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.js", filepath.Join(root, "web", "dist", "assets", "link.js")); err != nil {
		t.Fatal(err)
	}
	linked := mkManifest(merge(common, map[string]sourceEntry{
		"web/dist/index.html": fileEntry("index"), "web/dist/assets": dirEntry(),
		"web/dist/assets/target.js": fileEntry("target"),
		"web/dist/assets/link.js":   {Kind: 'L', Mode: 0o777, Value: []byte("target.js")},
	}))
	if r := inv(t, root, &before, linked); r.action != invalidationWorkspace {
		t.Fatalf("a symlink added under web/dist must invalidate the workspace: %+v", r)
	}
	if r := inv(t, root, &linked, before); r.action != invalidationWorkspace {
		t.Fatalf("a symlink removed under web/dist must invalidate the workspace: %+v", r)
	}
}
