package agyimages

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var (
	pngBytes = []byte("\x89PNG\r\n\x1a\nfake-body")
	jpgBytes = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 16}
)

func put(t *testing.T, root, rel string, b []byte) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func snap(t *testing.T, root string) Snapshot {
	t.Helper()
	s, err := TakeSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newImages(t *testing.T, root string, before Snapshot) Collected {
	return Select(snap(t, root).Difference(before), LocalSource{Root: root}, nil)
}

func names(c Collected) []string {
	var out []string
	for _, i := range c.Images {
		out = append(out, i.Rel)
	}
	return out
}

func shaOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestOnlyImagesCreatedAfterTheSnapshotAreCollected(t *testing.T) {
	root := t.TempDir()
	put(t, root, "old.png", pngBytes)
	before := snap(t, root)
	put(t, root, "mockup.png", pngBytes)
	put(t, root, "nested/icon.jpg", jpgBytes)
	got := newImages(t, root, before)
	if !reflect.DeepEqual(names(got), []string{"mockup.png", "nested/icon.jpg"}) {
		t.Fatalf("names = %v", names(got))
	}
	if got.Images[1].Kind != "jpg" {
		t.Fatalf("kind = %q", got.Images[1].Kind)
	}
}

func TestACopiedOldImageIsNotNewOnceTheOriginalIsKnown(t *testing.T) {
	root := t.TempDir()
	put(t, root, "base/render.png", pngBytes)
	before := snap(t, root)
	put(t, root, "copy/render.png", pngBytes)
	got := Select(snap(t, root).Difference(before), LocalSource{Root: root}, map[string]struct{}{shaOf(pngBytes): {}})
	if len(got.Images) != 0 {
		t.Fatalf("copy with known content collected: %v", names(got))
	}
}

func TestScratchAndHiddenDirectoriesAreNeverCollected(t *testing.T) {
	root := t.TempDir()
	before := snap(t, root)
	put(t, root, "scratch/tmp.png", pngBytes)
	put(t, root, ".system_generated/logs/a.png", pngBytes)
	put(t, root, ".user_uploaded/photo.png", pngBytes)
	put(t, root, "kept.png", pngBytes)
	if got := names(newImages(t, root, before)); !reflect.DeepEqual(got, []string{"kept.png"}) {
		t.Fatalf("names = %v", got)
	}
}

func TestExtensionIsNotTrustedContentIs(t *testing.T) {
	root := t.TempDir()
	before := snap(t, root)
	put(t, root, "notes.png", []byte("<html>not an image</html>"))
	put(t, root, "photo.bin", pngBytes)
	if got := names(newImages(t, root, before)); !reflect.DeepEqual(got, []string{"photo.bin"}) {
		t.Fatalf("names = %v", got)
	}
}

func TestSymlinksAreNeverFollowed(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	put(t, outside, "secret.png", pngBytes)
	before := snap(t, root)
	if err := os.Symlink(filepath.Join(outside, "secret.png"), filepath.Join(root, "link.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}
	if got := newImages(t, root, before); len(got.Images) != 0 {
		t.Fatalf("followed a symlink: %v", names(got))
	}
	if s := snap(t, root); len(s) != 0 {
		t.Fatalf("snapshot listed symlinks: %v", s.Sorted())
	}
	if _, ok := (LocalSource{Root: root}).Size("link.png"); ok {
		t.Fatal("LocalSource sized a symlink")
	}
}

func TestPerTurnCapAndSizeLimitAreReportedNotSilent(t *testing.T) {
	root := t.TempDir()
	before := snap(t, root)
	for i := 0; i < MaxPerTurn+2; i++ {
		put(t, root, fmt.Sprintf("img%02d.png", i), append(append([]byte{}, pngBytes...), byte(i)))
	}
	huge := make([]byte, MaxBytes+1)
	copy(huge, pngBytes)
	put(t, root, "zz-huge.png", huge)
	got := newImages(t, root, before)
	if len(got.Images) != MaxPerTurn || got.OverLimit != 2 || got.TooLarge != 1 {
		t.Fatalf("images=%d over=%d large=%d", len(got.Images), got.OverLimit, got.TooLarge)
	}
}

func TestExactlyMaxBytesIsStillCollected(t *testing.T) {
	body := make([]byte, MaxBytes)
	copy(body, pngBytes)
	p := Prefetched{Sizes: map[string]int64{"a.png": MaxBytes}, Bytes: map[string][]byte{"a.png": body}}
	if got := Select(Snapshot{"a.png": {}}, p, nil); len(got.Images) != 1 || got.TooLarge != 0 {
		t.Fatalf("images=%d large=%d", len(got.Images), got.TooLarge)
	}
}

func TestOversizeNonImageIsNotCountedAsTooLarge(t *testing.T) {
	p := Prefetched{Sizes: map[string]int64{"log.txt": MaxBytes + 1}}
	if got := Select(Snapshot{"log.txt": {}}, p, nil); got.TooLarge != 0 {
		t.Fatalf("too_large = %d", got.TooLarge)
	}
}

func TestUnreadableFilesAreCounted(t *testing.T) {
	p := Prefetched{Sizes: map[string]int64{"b.png": 3}, Bytes: map[string][]byte{}}
	got := Select(Snapshot{"a.png": {}, "b.png": {}}, p, nil)
	if got.Unreadable != 2 {
		t.Fatalf("unreadable = %d", got.Unreadable)
	}
}

func TestIdenticalContentIsCollectedOnceWithinATurnAndNeverAgain(t *testing.T) {
	root := t.TempDir()
	before := snap(t, root)
	put(t, root, "a.png", pngBytes)
	put(t, root, "b.png", pngBytes)
	got := newImages(t, root, before)
	if len(got.Images) != 1 || got.OverLimit != 0 {
		t.Fatalf("images=%d over=%d", len(got.Images), got.OverLimit)
	}
	known := map[string]struct{}{shaOf(pngBytes): {}}
	if again := Select(Snapshot{"a.png": {}}, LocalSource{Root: root}, known); len(again.Images) != 0 {
		t.Fatal("known content collected again")
	}
	if len(known) != 1 {
		t.Fatal("Select mutated the caller's known set")
	}
	put(t, root, "c.png", jpgBytes)
	if got := Select(Snapshot{"c.png": {}}, LocalSource{Root: root}, known); len(got.Images) != 1 || len(known) != 1 {
		t.Fatalf("images=%d known=%d", len(got.Images), len(known))
	}
}

func TestConversationDirThatDoesNotExistIsAnEmptySnapshot(t *testing.T) {
	if s := snap(t, filepath.Join(t.TempDir(), "nope")); len(s) != 0 {
		t.Fatalf("snapshot = %v", s.Sorted())
	}
}

func TestSniffKnowsTheFourFormatsAndNothingElse(t *testing.T) {
	cases := map[string]string{
		string(pngBytes):               "png",
		string(jpgBytes):               "jpg",
		"GIF89a....":                   "gif",
		"GIF87a....":                   "gif",
		"RIFF\x00\x00\x00\x00WEBPVP8 ": "webp",
		"RIFF\x00\x00\x00\x00WEBQVP8 ": "",
		"RIFF\x00\x00\x00\x00WEB":      "",
		"%PDF-1.7":                     "",
	}
	for in, want := range cases {
		if got := Sniff([]byte(in)); got != want {
			t.Errorf("Sniff(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMimeAndExtensionTables(t *testing.T) {
	for kind, want := range map[string]string{"jpg": "image/jpeg", "png": "image/png", "gif": "image/gif", "webp": "image/webp", "x": "image/webp"} {
		if got := MimeOf(kind); got != want {
			t.Errorf("MimeOf(%q) = %q", kind, got)
		}
	}
	for rel, want := range map[string]bool{"a.PNG": true, "a.jpeg": true, "a.jpg": true, "a.gif": true, "a.webp": true, "a.bmp": false, "png": false} {
		if got := LooksLikeImage(rel); got != want {
			t.Errorf("LooksLikeImage(%q) = %v", rel, got)
		}
	}
}

func TestSnapshotOrderFollowsPathComponents(t *testing.T) {
	got := Snapshot{"a-b": {}, "a/b": {}, "a": {}}.Sorted()
	if !reflect.DeepEqual(got, []string{"a", "a/b", "a-b"}) {
		t.Fatalf("order = %v", got)
	}
}

func TestRemoteListingRoundTripsAndDropsExcludedPaths(t *testing.T) {
	out := "./mockup.png\r\n./nested/icon.jpg\n./.system_generated/a.png\n./scratch/x.png\n\n"
	if got := ParseListing(out).Sorted(); !reflect.DeepEqual(got, []string{"mockup.png", "nested/icon.jpg"}) {
		t.Fatalf("listing = %v", got)
	}
}

func TestRemoteFetchParsesSizesAndBytesAndSkipsOversizeBodies(t *testing.T) {
	rels := []string{"a.png", "big.png"}
	out := fmt.Sprintf("@@0 %d\n%s\n@@1 %d\n@@2 3\nAAAA\n@@-1 3\nAAAA\n@@x\n", len(pngBytes), base64.StdEncoding.EncodeToString(pngBytes), MaxBytes+1)
	p := ParseFetch(out, rels)
	if sz, ok := p.Size("a.png"); !ok || sz != int64(len(pngBytes)) {
		t.Fatalf("a.png size = %d %v", sz, ok)
	}
	if b, ok := p.Read("a.png"); !ok || string(b) != string(pngBytes) {
		t.Fatal("a.png bytes")
	}
	if sz, ok := p.Size("big.png"); !ok || sz != MaxBytes+1 {
		t.Fatalf("big.png size = %d", sz)
	}
	if _, ok := p.Read("big.png"); ok {
		t.Fatal("oversize body was read")
	}
	if len(p.Sizes) != 2 {
		t.Fatalf("out-of-range index recorded: %v", p.Sizes)
	}
	got := Select(Snapshot{"a.png": {}, "big.png": {}}, p, nil)
	if len(got.Images) != 1 || got.TooLarge != 1 {
		t.Fatalf("images=%d large=%d", len(got.Images), got.TooLarge)
	}
}

func TestRemoteFetchScriptQuotesPathsAndChecksLinks(t *testing.T) {
	s := RemoteFetchScript("/home/u/brain/c1", []string{"it's.png"})
	if !strings.Contains(s, `'./it'\''s.png'`) || !strings.Contains(s, "! -L") || !strings.Contains(s, fmt.Sprintf("-le %d", MaxBytes)) {
		t.Fatalf("script = %s", s)
	}
	if !strings.Contains(RemoteListScript("/b"), "-name '.?*'") {
		t.Fatal("list script lost the hidden prune")
	}
}

const realFailure = "image generation quota exceeded, try again later: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model. Your quota will reset after 4h44m29s.: RESOURCE_EXHAUSTED (code 429): You have exhausted your capacity on this model. Your quota will reset after 4h44m29s."

func planner(tool string) string {
	b, _ := json.Marshal(map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "status": "DONE", "created_at": "2026-11-26T02:30:31Z", "tool_calls": []any{map[string]any{"name": tool, "args": map[string]any{}}}})
	return string(b)
}

func result(status string, errText *string, content string) string {
	v := map[string]any{"type": "GENERIC", "source": "MODEL", "status": status, "created_at": "2026-11-26T02:30:35Z", "content": content}
	if errText != nil {
		v["error"] = *errText
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func ptr(s string) *string { return &s }

func TestOnlyTheImageToolsOwnFailureIsAQuotaBanner(t *testing.T) {
	since := "2026-11-26T01:00:00Z"
	real := planner("generate_image") + "\n" + result("ERROR", ptr(realFailure), "Encountered error in step execution: "+realFailure)
	if got := ImageQuotaSince(real, since); got == nil || *got != "reset after 4h44m29s" {
		t.Fatalf("real failure = %v", got)
	}
	none := map[string]string{
		"read back":     planner("view_file") + "\n" + result("DONE", nil, `Showing lines 1-2 of 2\n1: {"error":"`+realFailure+`"}`),
		"quoted error":  planner("view_file") + "\n" + result("ERROR", ptr("read failed: "+realFailure), ""),
		"other tool":    planner("send_message") + "\n" + result("ERROR", ptr(realFailure), ""),
		"prefixed":      planner("generate_image") + "\n" + result("ERROR", ptr("read failed: "+realFailure), ""),
		"not json":      "not json\n",
		"done status":   planner("generate_image") + "\n" + result("DONE", ptr(realFailure), ""),
		"later planner": planner("generate_image") + "\n" + planner("view_file") + "\n" + result("ERROR", ptr(realFailure), ""),
	}
	for name, jsonl := range none {
		if got := ImageQuotaSince(jsonl, since); got != nil {
			t.Errorf("%s: got %q", name, *got)
		}
	}
	prev := planner("generate_image") + "\n" + result("ERROR", ptr(realFailure), "")
	if got := ImageQuotaSince(prev, "2026-11-26T03:00:00Z"); got != nil {
		t.Fatalf("previous turn's banner counted: %q", *got)
	}
	bare := planner("generate_image") + "\n" + result("ERROR", ptr("  Image generation quota exceeded"), "")
	if got := ImageQuotaSince(bare, since); got == nil || *got != "" {
		t.Fatalf("banner without reset = %v", got)
	}
	if got := ImageQuotaSince(real, "not a time"); got != nil {
		t.Fatal("bad since accepted")
	}
}
