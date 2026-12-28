//go:build unix

package outbox

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func setup(t *testing.T) (dataDir, outboxDir string) {
	t.Helper()
	dataDir = t.TempDir()
	outboxDir = filepath.Join(dataDir, "outbox", "bot1")
	if err := os.MkdirAll(outboxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dataDir, outboxDir
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func names(files []map[string]any) []string {
	out := []string{}
	for _, f := range files {
		out = append(out, f["name"].(string))
	}
	return out
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func TestDirForOnlyBotIDPicksTheDirectory(t *testing.T) {
	for _, bad := range []string{"", "../x", "a/b", "a.b", "a b"} {
		if _, ok := DirFor("/data", bad); ok {
			t.Fatalf("DirFor accepted %q", bad)
		}
	}
	dir, ok := DirFor("/data", "bot1")
	if !ok || dir != "/data/outbox/bot1" {
		t.Fatalf("DirFor = %q, %v", dir, ok)
	}
}

func TestOpenDownloadOnlyInsideOutbox(t *testing.T) {
	dataDir, outboxDir := setup(t)
	write(t, filepath.Join(outboxDir, "note.txt"), "hello")
	write(t, filepath.Join(dataDir, "secret.txt"), "outside")

	for _, bad := range []string{"../../secret.txt", "../secret.txt", filepath.Join(dataDir, "secret.txt"), "a/../note.txt", "./note.txt", ".hidden", "a//b.txt", "../"} {
		if f, _, ok := OpenDownload(dataDir, "bot1", bad); ok {
			f.Close()
			t.Fatalf("OpenDownload accepted %q", bad)
		}
	}
	f, name, ok := OpenDownload(dataDir, "bot1", "note.txt")
	if !ok || name != "note.txt" {
		t.Fatalf("OpenDownload note.txt = %q, %v", name, ok)
	}
	f.Close()
	f, _, ok = OpenDownload(dataDir, "bot1", filepath.Join(outboxDir, "note.txt"))
	if !ok {
		t.Fatal("absolute path inside the outbox should resolve")
	}
	f.Close()
}

func TestNestedSafePathsAndBoundaryGuards(t *testing.T) {
	dataDir, outboxDir := setup(t)
	write(t, filepath.Join(outboxDir, "sub", "deep", "a.txt"), "x")
	f, name, ok := OpenDownload(dataDir, "bot1", "sub/deep/a.txt")
	if !ok || name != "a.txt" {
		t.Fatalf("nested open = %q, %v", name, ok)
	}
	f.Close()
	for _, bad := range []string{"sub/.hidden/a.txt", "sub/auth.json", "sub/x.db", "sub/key.pem"} {
		if _, _, ok := OpenDownload(dataDir, "bot1", bad); ok {
			t.Fatalf("nested withheld %q accepted", bad)
		}
	}
}

func TestSymlinkInsideOutboxIsNeverFollowed(t *testing.T) {
	dataDir, outboxDir := setup(t)
	outside := filepath.Join(dataDir, "outside.txt")
	write(t, outside, "keep")
	if err := os.Symlink(outside, filepath.Join(outboxDir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if f, _, ok := OpenDownload(dataDir, "bot1", "link.txt"); ok {
		f.Close()
		t.Fatal("symlink downloaded")
	}
	l, ok := ListLocal(dataDir, "bot1", time.Now().Unix())
	if !ok || contains(names(l.Files), "link.txt") {
		t.Fatalf("symlink listed: %v", names(l.Files))
	}
}

func TestSymlinkedOutboxIsNeitherListedNorServed(t *testing.T) {
	dataDir := t.TempDir()
	real := t.TempDir()
	write(t, filepath.Join(real, "bot1", "note.txt"), "hi")
	if err := os.MkdirAll(filepath.Join(dataDir, "outbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(real, "bot1"), filepath.Join(dataDir, "outbox", "bot1")); err != nil {
		t.Fatal(err)
	}
	if _, ok := ListLocal(dataDir, "bot1", time.Now().Unix()); ok {
		t.Fatal("symlinked outbox listed")
	}
	if f, _, ok := OpenDownload(dataDir, "bot1", "note.txt"); ok {
		f.Close()
		t.Fatal("symlinked outbox served")
	}
}

func TestDownloadRefusesSymlinkSwappedInAfterListing(t *testing.T) {
	dataDir, outboxDir := setup(t)
	outside := filepath.Join(dataDir, "outside.txt")
	write(t, outside, "keep")
	write(t, filepath.Join(outboxDir, "a.txt"), "ok")
	if _, ok := ListLocal(dataDir, "bot1", time.Now().Unix()); !ok {
		t.Fatal("list failed")
	}
	if err := os.Remove(filepath.Join(outboxDir, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(outboxDir, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if f, _, ok := OpenDownload(dataDir, "bot1", "a.txt"); ok {
		f.Close()
		t.Fatal("swapped symlink served on the next download")
	}
}

func TestHardLinkedFileRefused(t *testing.T) {
	dataDir, outboxDir := setup(t)
	write(t, filepath.Join(outboxDir, "a.txt"), "ok")
	if err := os.Link(filepath.Join(outboxDir, "a.txt"), filepath.Join(dataDir, "alias.txt")); err != nil {
		t.Fatal(err)
	}
	if f, _, ok := OpenDownload(dataDir, "bot1", "a.txt"); ok {
		f.Close()
		t.Fatal("hard-linked file served")
	}
	l, ok := ListLocal(dataDir, "bot1", time.Now().Unix())
	if !ok || contains(names(l.Files), "a.txt") {
		t.Fatalf("hard-linked file listed: %v", names(l.Files))
	}
}

func TestWithheldNamesAndContentNeverListedOrServed(t *testing.T) {
	dataDir, outboxDir := setup(t)
	for _, n := range []string{"auth.json", "x.sqlite", "y.db", "k.pem", ".env", "id_rsa.txt"} {
		write(t, filepath.Join(outboxDir, n), "body")
	}
	write(t, filepath.Join(outboxDir, "renamed.txt"), "SQLite format 3\x00rest")
	write(t, filepath.Join(outboxDir, "key.txt"), "-----BEGIN PRIVATE KEY-----\nabc")
	write(t, filepath.Join(outboxDir, "ok.txt"), "fine")
	l, ok := ListLocal(dataDir, "bot1", time.Now().Unix())
	if !ok {
		t.Fatal("list failed")
	}
	if got := names(l.Files); len(got) != 1 || got[0] != "ok.txt" {
		t.Fatalf("listed %v", got)
	}
	for _, n := range []string{"auth.json", "x.db", "k.pem"} {
		if f, _, ok := OpenDownload(dataDir, "bot1", n); ok {
			f.Close()
			t.Fatalf("%s served", n)
		}
	}
	for _, n := range []string{"renamed.txt", "key.txt"} {
		f, _, ok := OpenDownload(dataDir, "bot1", n)
		if !ok {
			continue
		}
		if _, ok := DownloadSize(f); ok {
			f.Close()
			t.Fatalf("%s content served", n)
		}
		f.Close()
	}
}

func TestListRemainingSecsAndOrder(t *testing.T) {
	dataDir, outboxDir := setup(t)
	write(t, filepath.Join(outboxDir, "old.txt"), "a")
	write(t, filepath.Join(outboxDir, "new.txt"), "b")
	now := time.Now().Unix()
	if err := os.Chtimes(filepath.Join(outboxDir, "old.txt"), time.Unix(now-600, 0), time.Unix(now-600, 0)); err != nil {
		t.Fatal(err)
	}
	l, ok := ListLocal(dataDir, "bot1", now)
	if !ok {
		t.Fatal("list failed")
	}
	got := names(l.Files)
	if len(got) != 2 || got[0] != "new.txt" {
		t.Fatalf("order %v", got)
	}
	for _, f := range l.Files {
		rem := f["remaining_secs"].(int64)
		if rem <= 0 || rem > TTLSecs {
			t.Fatalf("remaining %d out of range", rem)
		}
	}
}

func TestListMissingOutboxIsEmptyNotUntrusted(t *testing.T) {
	dataDir := t.TempDir()
	l, ok := ListLocal(dataDir, "bot9", time.Now().Unix())
	if !ok || len(l.Files) != 0 || l.Dir == "" {
		t.Fatalf("missing outbox = %+v, %v", l, ok)
	}
}

func TestAgyImageNamesAreLeftOutOfTheLocalListingLikeRust(t *testing.T) {
	dataDir, outboxDir := setup(t)
	sha := strings.Repeat("a", 64)
	write(t, filepath.Join(outboxDir, "agy-images", sha+".png"), "png")
	write(t, filepath.Join(outboxDir, "agy-images", "x.png"), "png")
	l, ok := ListLocal(dataDir, "bot1", time.Now().Unix())
	if !ok {
		t.Fatal("outbox with an agy-images directory not listed")
	}
	var names []string
	for _, f := range l.Files {
		names = append(names, f["name"].(string))
	}
	if !slices.Contains(names, "agy-images/x.png") || slices.Contains(names, "agy-images/"+sha+".png") {
		t.Fatalf("names = %v", names)
	}
}

func TestDownloadSizeRefusesOversizeAndWithheldHead(t *testing.T) {
	dataDir, outboxDir := setup(t)
	big := filepath.Join(outboxDir, "big.bin")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	g, _, ok := OpenDownload(dataDir, "bot1", "big.bin")
	if !ok {
		t.Fatal("open big")
	}
	if _, ok := DownloadSize(g); ok {
		t.Fatal("oversize download accepted")
	}
	g.Close()
}

func TestContentDispositionIsAttachmentWithUsableFilename(t *testing.T) {
	got := ContentDisposition("報告 final.txt", false)
	if !strings.HasPrefix(got, `attachment; filename="___final.txt"; filename*=UTF-8''`) {
		t.Fatalf("disposition = %q", got)
	}
	if !strings.Contains(got, "%E5%A0%B1") {
		t.Fatalf("disposition missing encoded name: %q", got)
	}
	if !strings.HasPrefix(ContentDisposition("a.png", true), "inline;") {
		t.Fatal("inline disposition not inline")
	}
}

func TestInlineMimeNeverExecutable(t *testing.T) {
	for ext := range inlinePreview {
		m := MimeOf("x." + ext)
		if strings.Contains(m, "html") || strings.Contains(m, "javascript") || strings.Contains(m, "svg") {
			t.Fatalf("inline ext %s maps to executable %s", ext, m)
		}
	}
	if IsInlineAllowed("x.html") || IsInlineAllowed("x.svg") {
		t.Fatal("html or svg inline-allowed")
	}
	if MimeOf("x.html") != "application/octet-stream" {
		t.Fatal("html not octet-stream")
	}
	wantAudio := map[string]string{
		"a.wav": "audio/wav", "a.WAV": "audio/wav",
		"a.mp3": "audio/mpeg", "a.m4a": "audio/mp4", "a.aac": "audio/aac",
		"a.ogg": "audio/ogg", "a.oga": "audio/ogg", "a.opus": "audio/ogg",
		"a.flac": "audio/flac", "a.weba": "audio/webm",
	}
	for name, want := range wantAudio {
		if got := MimeOf(name); got != want {
			t.Fatalf("MimeOf(%s) = %q, want %q", name, got, want)
		}
		if !IsInlineAllowed(name) {
			t.Fatalf("IsInlineAllowed(%s) = false, want true", name)
		}
	}
}

func TestResolveImageOnlyInsideProject(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	write(t, filepath.Join(root, "img", "a.png"), "png")
	write(t, filepath.Join(outside, "b.png"), "png")
	if f, _, ok := ResolveImage(root, "", filepath.Join(outside, "b.png")); ok {
		f.Close()
		t.Fatal("absolute path outside the project resolved")
	}
	if f, _, ok := ResolveImage(root, "", "../b.png"); ok {
		f.Close()
		t.Fatal("parent escape resolved")
	}
	f, mime, ok := ResolveImage(root, "", "img/a.png")
	if !ok || mime != "image/png" {
		t.Fatalf("project image = %q, %v", mime, ok)
	}
	f.Close()
}

func TestResolveImageRelativeFromCwd(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "work", "pics", "c.jpg"), "jpg")
	f, mime, ok := ResolveImage(root, filepath.Join(root, "work"), "pics/c.jpg")
	if !ok || mime != "image/jpeg" {
		t.Fatalf("cwd relative = %q, %v", mime, ok)
	}
	f.Close()
}

func TestResolveImagePercentEncoded(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "my pic.webp"), "webp")
	f, mime, ok := ResolveImage(root, "", "my%20pic.webp")
	if !ok || mime != "image/webp" {
		t.Fatalf("percent = %q, %v", mime, ok)
	}
	f.Close()
}

func TestResolveImageRefusesSymlinkAndNonImage(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	write(t, filepath.Join(outside, "s.png"), "png")
	if err := os.Symlink(filepath.Join(outside, "s.png"), filepath.Join(root, "link.png")); err != nil {
		t.Fatal(err)
	}
	if f, _, ok := ResolveImage(root, "", "link.png"); ok {
		f.Close()
		t.Fatal("symlink image resolved")
	}
	write(t, filepath.Join(root, "notes.txt"), "x")
	if _, _, ok := ResolveImage(root, "", "notes.txt"); ok {
		t.Fatal("non-image resolved")
	}
}

func TestDeleteRemovesFileAndEmptyNestedParents(t *testing.T) {
	dataDir, outboxDir := setup(t)
	write(t, filepath.Join(outboxDir, "a", "b", "c.txt"), "x")
	if !DeleteLocal(dataDir, "bot1", "a/b/c.txt") {
		t.Fatal("delete failed")
	}
	if _, err := os.Lstat(filepath.Join(outboxDir, "a")); !os.IsNotExist(err) {
		t.Fatal("empty parent kept")
	}
	if _, err := os.Stat(outboxDir); err != nil {
		t.Fatal("root removed")
	}
	leftovers, _ := filepath.Glob(filepath.Join(outboxDir, ".am-outbox-delete-*"))
	if len(leftovers) != 0 {
		t.Fatalf("quarantine left behind: %v", leftovers)
	}
}

func TestDeleteRejectsLinksAndNeverUnlinksAReplacement(t *testing.T) {
	dataDir, outboxDir := setup(t)
	outside := filepath.Join(dataDir, "outside.txt")
	write(t, outside, "keep")
	file := filepath.Join(outboxDir, "note.txt")
	if err := os.Symlink(outside, file); err != nil {
		t.Fatal(err)
	}
	if DeleteLocal(dataDir, "bot1", "note.txt") {
		t.Fatal("symlink deleted")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	write(t, file, "original")
	if deleteWith(dataDir, "bot1", "note.txt", func() {
		if err := os.Rename(file, filepath.Join(outboxDir, "original")); err != nil {
			t.Fatal(err)
		}
		write(t, file, "replacement")
	}) {
		t.Fatal("replacement deleted")
	}
	body, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(body, []byte("replacement")) {
		t.Fatalf("replacement lost: %q %v", body, err)
	}
	if deleteWith(dataDir, "bot1", "note.txt", func() {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, file); err != nil {
			t.Fatal(err)
		}
	}) {
		t.Fatal("symlink swapped in before capture was deleted")
	}
	if fi, err := os.Lstat(file); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("swapped symlink not left in place")
	}
	if body, _ := os.ReadFile(outside); string(body) != "keep" {
		t.Fatal("link target touched")
	}
}

func TestDeleteRefusesWithheldAndHardLinked(t *testing.T) {
	dataDir, outboxDir := setup(t)
	write(t, filepath.Join(outboxDir, "renamed.txt"), "SQLite format 3\x00x")
	if DeleteLocal(dataDir, "bot1", "renamed.txt") {
		t.Fatal("withheld file deleted")
	}
	write(t, filepath.Join(outboxDir, "h.txt"), "ok")
	if err := os.Link(filepath.Join(outboxDir, "h.txt"), filepath.Join(dataDir, "h2.txt")); err != nil {
		t.Fatal(err)
	}
	if DeleteLocal(dataDir, "bot1", "h.txt") {
		t.Fatal("hard-linked file deleted")
	}
}

func TestDeleteRefusesTraversal(t *testing.T) {
	dataDir, outboxDir := setup(t)
	write(t, filepath.Join(dataDir, "victim.txt"), "x")
	for _, bad := range []string{"../../victim.txt", "/" + filepath.Join(dataDir, "victim.txt"), "a/../victim.txt", ".hidden", "./note.txt"} {
		if DeleteLocal(dataDir, "bot1", bad) {
			t.Fatalf("delete accepted %q", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(dataDir, "victim.txt")); err != nil {
		t.Fatal("victim removed")
	}
	_ = outboxDir
}

func TestDeleteRefusesShapesRustRejects(t *testing.T) {
	dataDir, outboxDir := setup(t)
	write(t, filepath.Join(outboxDir, "a.txt"), "keep")
	write(t, filepath.Join(outboxDir, "sub", "dbl.txt"), "keep")
	write(t, filepath.Join(outboxDir, "sub", "dot.txt"), "keep")
	for _, bad := range []string{
		filepath.Join(outboxDir, "a.txt"),
		"sub//dbl.txt",
		"sub/./dot.txt",
		"a.txt/",
		"/a.txt",
	} {
		if DeleteLocal(dataDir, "bot1", bad) {
			t.Fatalf("delete accepted %q", bad)
		}
	}
	for _, keep := range []string{"a.txt", "sub/dbl.txt", "sub/dot.txt"} {
		if _, err := os.Stat(filepath.Join(outboxDir, keep)); err != nil {
			t.Fatalf("%s removed: %v", keep, err)
		}
	}
}

func TestDownloadAndDeleteRequireAsciiAlnumBotID(t *testing.T) {
	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, "outbox", "bot-with-dash")
	write(t, filepath.Join(dir, "a.txt"), "keep")
	if f, _, ok := OpenDownload(dataDir, "bot-with-dash", "a.txt"); ok {
		f.Close()
		t.Fatal("non-alnum bot id downloaded")
	}
	if DeleteLocal(dataDir, "bot-with-dash", "a.txt") {
		t.Fatal("non-alnum bot id deleted")
	}
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); err != nil {
		t.Fatalf("file removed: %v", err)
	}
}

func TestReadImageCapsOversizeAndGrowth(t *testing.T) {
	if _, ok := readCapped(strings.NewReader(strings.Repeat("x", 11)), 10); ok {
		t.Fatal("reader that grows past the limit was accepted")
	}
	if data, ok := readCapped(strings.NewReader(strings.Repeat("x", 10)), 10); !ok || len(data) != 10 {
		t.Fatalf("exact-limit read = %d, %v", len(data), ok)
	}
	dataDir, outboxDir := setup(t)
	big := filepath.Join(outboxDir, "big.png")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxImageBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "x.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	img, _, ok := ResolveImage(root, "", "x.png")
	if !ok {
		t.Fatal("small image did not resolve")
	}
	if _, ok := ReadImage(img); !ok {
		t.Fatal("small image refused")
	}
	img.Close()
	g, _, ok := OpenDownload(dataDir, "bot1", "big.png")
	if !ok {
		t.Fatal("open big.png")
	}
	if _, ok := ReadImage(g); ok {
		t.Fatal("oversize image read")
	}
	g.Close()
}

func TestDeleteFailedRestoreDoesNotLeaveHiddenQuarantineCopy(t *testing.T) {
	dataDir, outboxDir := setup(t)
	file := filepath.Join(outboxDir, "note.txt")
	write(t, file, "original")
	err := deleteIn(
		dataDir,
		[]string{"outbox", "bot1"},
		[]string{"note.txt"},
		true,
		func() {
			if err := os.Rename(file, filepath.Join(outboxDir, "original")); err != nil {
				t.Fatal(err)
			}
			write(t, file, "replacement-1")
		},
		func() {
			write(t, file, "replacement-2")
		},
	)
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	body, err := os.ReadFile(file)
	if err != nil || string(body) != "replacement-2" {
		t.Fatalf("file = %q, %v", body, err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(outboxDir, ".am-outbox-delete-*"))
	if len(leftovers) != 0 {
		t.Fatalf("quarantine left behind: %v", leftovers)
	}
}

func TestOldMtimeNewCtimeOrdersFirstAndCarriesLanded(t *testing.T) {
	dataDir, outboxDir := setup(t)
	olderPath := filepath.Join(outboxDir, "older.txt")
	write(t, olderPath, "older")
	olderMtime := time.Now().Add(-60 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(olderPath, olderMtime, olderMtime); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	movedPath := filepath.Join(outboxDir, "moved.txt")
	write(t, movedPath, "moved")
	movedMtime := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(movedPath, movedMtime, movedMtime); err != nil {
		t.Fatal(err)
	}

	now := time.Now().Unix()
	l, ok := ListLocal(dataDir, "bot1", now)
	if !ok || len(l.Files) != 2 {
		t.Fatalf("ListLocal = %v, %+v", ok, l.Files)
	}
	if l.Files[0]["name"] != "moved.txt" {
		t.Fatalf("first file = %v, want moved.txt", l.Files[0]["name"])
	}
	movedLanded, ok := l.Files[0]["landed"].(int64)
	if !ok {
		t.Fatalf("landed missing or wrong type: %T %v", l.Files[0]["landed"], l.Files[0]["landed"])
	}
	olderLanded, ok := l.Files[1]["landed"].(int64)
	if !ok {
		t.Fatalf("second landed missing: %T %v", l.Files[1]["landed"], l.Files[1]["landed"])
	}
	if movedLanded <= olderLanded {
		t.Fatalf("moved landed %d <= older landed %d", movedLanded, olderLanded)
	}
	if movedMod := l.Files[0]["modified"].(int64); movedLanded <= movedMod {
		t.Fatalf("moved landed %d should exceed old mtime %d", movedLanded, movedMod)
	}

	dir, exists, err := OpenShareDir(dataDir, "bot1")
	if err != nil || !exists {
		t.Fatalf("OpenShareDir = %v, %v", exists, err)
	}
	defer dir.Close()
	shared, ok := ScanChecked(dir)
	if !ok || len(shared) != 2 {
		t.Fatalf("ScanChecked = %v, %+v", ok, shared)
	}
	if shared[0].Name != "moved.txt" || shared[0].Landed <= shared[1].Landed {
		t.Fatalf("ScanChecked order/landed = %+v", shared)
	}
}
