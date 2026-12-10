package start

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func runScript(t *testing.T, script string, path string) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	if path != "" {
		cmd.Env = append(os.Environ(), "PATH="+path)
	}
	out, _ := cmd.Output()
	return string(out)
}

func stageDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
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

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func stem(s string) *string { return &s }

func TestSymlinkedProjectsDirsReportSameAndCopyNothing(t *testing.T) {
	base := stageDir(t)
	old := filepath.Join(base, "old-projects")
	write(t, filepath.Join(old, "cwd-key", "sid.jsonl"), "orig")
	newDir := filepath.Join(base, "new-projects")
	if err := os.Symlink(old, newDir); err != nil {
		t.Fatal(err)
	}
	if out := runScript(t, remoteStageScript(old, newDir, "cwd-key", "sid.jsonl", nil), ""); !strings.Contains(out, "AM_SAME") {
		t.Fatal(out)
	}
}

func TestDifferentDirsCopyTheTranscriptAndItsCompanion(t *testing.T) {
	base := stageDir(t)
	old := filepath.Join(base, "old-projects")
	write(t, filepath.Join(old, "cwd-key", "sid.jsonl"), "hello")
	write(t, filepath.Join(old, "cwd-key", "sid", "extra.txt"), "companion")
	newDir := filepath.Join(base, "new-projects")
	if out := runScript(t, remoteStageScript(old, newDir, "cwd-key", "sid.jsonl", stem("sid")), ""); !strings.Contains(out, "AM_STAGED") {
		t.Fatal(out)
	}
	if read(t, filepath.Join(newDir, "cwd-key", "sid.jsonl")) != "hello" || read(t, filepath.Join(newDir, "cwd-key", "sid", "extra.txt")) != "companion" {
		t.Fatal("copy content")
	}
}

func TestTheRemoteCopyIsPrivateAndLeavesNoTempFile(t *testing.T) {
	base := stageDir(t)
	old := filepath.Join(base, "old-projects")
	write(t, filepath.Join(old, "k", "sid.jsonl"), "hello")
	write(t, filepath.Join(old, "k", "sid", "sub", "n.txt"), "c")
	newDir := filepath.Join(base, "new-projects")
	if out := runScript(t, remoteStageScript(old, newDir, "k", "sid.jsonl", stem("sid")), ""); !strings.Contains(out, "AM_STAGED") {
		t.Fatal(out)
	}
	if mode(t, filepath.Join(newDir, "k", "sid.jsonl")) != 0o600 || mode(t, filepath.Join(newDir, "k")) != 0o700 || mode(t, filepath.Join(newDir, "k", "sid", "sub", "n.txt")) != 0o600 {
		t.Fatal("modes")
	}
	if got := names(t, filepath.Join(newDir, "k")); !slices.Equal(got, []string{"sid", "sid.jsonl"}) {
		t.Fatalf("不能留下暫存檔：%q", got)
	}
}

func TestTheRemoteCopyNeverTruncatesADestinationThatAlreadyContinued(t *testing.T) {
	base := stageDir(t)
	old, newDir := filepath.Join(base, "old-projects"), filepath.Join(base, "new-projects")
	write(t, filepath.Join(old, "k", "sid.jsonl"), "{\"a\":1}\n")
	write(t, filepath.Join(newDir, "k", "sid.jsonl"), "{\"a\":1}\n{\"b\":2}\n")
	if out := runScript(t, remoteStageScript(old, newDir, "k", "sid.jsonl", nil), ""); !strings.Contains(out, "AM_STAGED") {
		t.Fatal(out)
	}
	if read(t, filepath.Join(newDir, "k", "sid.jsonl")) != "{\"a\":1}\n{\"b\":2}\n" {
		t.Fatal("truncated")
	}
}

func TestADivergedRemoteDestinationIsSetAsideNotDestroyed(t *testing.T) {
	base := stageDir(t)
	old, newDir := filepath.Join(base, "old-projects"), filepath.Join(base, "new-projects")
	write(t, filepath.Join(old, "k", "sid.jsonl"), "{\"a\":1}\n{\"src\":1}\n")
	write(t, filepath.Join(newDir, "k", "sid.jsonl"), "{\"a\":1}\n{\"dest\":1}\n")
	if out := runScript(t, remoteStageScript(old, newDir, "k", "sid.jsonl", nil), ""); !strings.Contains(out, "AM_STAGED") {
		t.Fatal(out)
	}
	if read(t, filepath.Join(newDir, "k", "sid.jsonl")) != "{\"a\":1}\n{\"src\":1}\n" {
		t.Fatal("not replaced")
	}
	var aside []string
	for _, n := range names(t, filepath.Join(newDir, "k")) {
		if n != "sid.jsonl" {
			aside = append(aside, n)
		}
	}
	if len(aside) != 1 || strings.HasSuffix(aside[0], ".jsonl") || read(t, filepath.Join(newDir, "k", aside[0])) != "{\"a\":1}\n{\"dest\":1}\n" {
		t.Fatal(aside)
	}
}

func bsdStatDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(stageDir(t), "bsd-bin")
	write(t, filepath.Join(dir, "stat"), `#!/bin/sh
fmt=; path=
while [ $# -gt 0 ]; do
  case "$1" in -c) exit 1;; -L) ;; -f) fmt=$2; shift;; *) path=$1;; esac
  shift
done
gfmt=$(printf '%s' "$fmt" | sed -e 's/%l/%h/g' -e 's/%z/%s/g')
case "$path" in
  /dev/fd/*) out=$(/usr/bin/stat -L -c "$gfmt" "$path") || exit 1; printf '%s\n' "$out" | sed 's/^[0-9]* /1318745794 /' ;;
  *) /usr/bin/stat -L -c "$gfmt" "$path" ;;
esac
`)
	if err := os.Chmod(filepath.Join(dir, "stat"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestABSDHostStagesTheTranscriptInsteadOfCallingItMissing(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the fake BSD stat wraps GNU /usr/bin/stat")
	}
	base := stageDir(t)
	old, newDir := filepath.Join(base, "old-projects"), filepath.Join(base, "new-projects")
	write(t, filepath.Join(old, "k", "sid.jsonl"), "{\"a\":1}\n")
	path := bsdStatDir(t) + ":" + os.Getenv("PATH")
	if out := runScript(t, remoteStageScript(old, newDir, "k", "sid.jsonl", nil), path); !strings.Contains(out, "AM_STAGED") {
		t.Fatal(out)
	}
	if read(t, filepath.Join(newDir, "k", "sid.jsonl")) != "{\"a\":1}\n" {
		t.Fatal("BSD fixture content changed")
	}
	if out := runScript(t, remoteStageScript(old, old, "k", "sid.jsonl", nil), path); !strings.Contains(out, "AM_SAME") {
		t.Fatal(out)
	}
}

func TestIdentitiesSharingOneProjectsDirThroughASymlinkAreTheSamePlaceBothWays(t *testing.T) {
	base := stageDir(t)
	real := filepath.Join(base, "real-projects")
	write(t, filepath.Join(real, "k", "sid.jsonl"), "{\"a\":1}\n")
	link := filepath.Join(base, "linked-projects")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{link, real}, {real, link}} {
		if out := runScript(t, remoteStageScript(pair[0], pair[1], "k", "sid.jsonl", nil), ""); !strings.Contains(out, "AM_SAME") {
			t.Fatal(out)
		}
	}
	if got := names(t, filepath.Join(real, "k")); len(got) != 1 {
		t.Fatalf("不該留下暫存檔或備份：%q", got)
	}
	secret := filepath.Join(base, "secret")
	write(t, secret, "TOKEN")
	if err := os.Symlink(secret, filepath.Join(real, "k", "evil.jsonl")); err != nil {
		t.Fatal(err)
	}
	if out := runScript(t, remoteStageScript(link, real, "k", "evil.jsonl", nil), ""); !strings.Contains(out, "AM_MISSING") {
		t.Fatal(out)
	}
}

func TestASymlinkedRemoteSourceIsReportedMissingAndCopiesNothing(t *testing.T) {
	base := stageDir(t)
	old, newDir := filepath.Join(base, "old-projects"), filepath.Join(base, "new-projects")
	secret := filepath.Join(base, "secret")
	write(t, secret, "TOKEN")
	if err := os.MkdirAll(filepath.Join(old, "k"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(old, "k", "sid.jsonl")); err != nil {
		t.Fatal(err)
	}
	if out := runScript(t, remoteStageScript(old, newDir, "k", "sid.jsonl", nil), ""); !strings.Contains(out, "AM_MISSING") {
		t.Fatal(out)
	}
	if exists(newDir) {
		t.Fatal("符號連結被跟著複製")
	}
}

func TestARemoteProjectsSymlinkCannotImportATranscriptFromAnotherTree(t *testing.T) {
	base := stageDir(t)
	real := filepath.Join(base, "private-projects")
	write(t, filepath.Join(real, "k", "sid.jsonl"), "private transcript")
	old, newDir := filepath.Join(base, "old-projects"), filepath.Join(base, "new-projects")
	if err := os.Symlink(real, old); err != nil {
		t.Fatal(err)
	}
	if out := runScript(t, remoteStageScript(old, newDir, "k", "sid.jsonl", nil), ""); !strings.Contains(out, "AM_MISSING") {
		t.Fatal(out)
	}
	if exists(newDir) {
		t.Fatal("transcript outside the owned projects tree was copied")
	}
}

func TestARemoteDestinationCwdSymlinkCannotWriteIntoAnotherTree(t *testing.T) {
	base := stageDir(t)
	old, newDir, outside := filepath.Join(base, "old-projects"), filepath.Join(base, "new-projects"), filepath.Join(base, "outside")
	write(t, filepath.Join(old, "k", "sid.jsonl"), "private transcript")
	for _, d := range []string{outside, newDir} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(newDir, "k")); err != nil {
		t.Fatal(err)
	}
	if out := runScript(t, remoteStageScript(old, newDir, "k", "sid.jsonl", nil), ""); !strings.Contains(out, "AM_MKDIR_FAILED") && !strings.Contains(out, "AM_MISSING") {
		t.Fatal(out)
	}
	if exists(filepath.Join(outside, "sid.jsonl")) {
		t.Fatal("destination cwd symlink was followed")
	}
}

func TestARemoteHardLinkedSourceIsNotTreatedAsATranscript(t *testing.T) {
	base := stageDir(t)
	old, newDir := filepath.Join(base, "old-projects"), filepath.Join(base, "new-projects")
	secret := filepath.Join(base, "credential")
	write(t, secret, "sensitive value")
	if err := os.MkdirAll(filepath.Join(old, "k"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(secret, filepath.Join(old, "k", "sid.jsonl")); err != nil {
		t.Fatal(err)
	}
	if out := runScript(t, remoteStageScript(old, newDir, "k", "sid.jsonl", nil), ""); !strings.Contains(out, "AM_MISSING") {
		t.Fatal(out)
	}
	if exists(newDir) {
		t.Fatal("hard-linked credential was copied as a transcript")
	}
}

func TestASourceSwappedToASymlinkAtCopyTimeIsNotRead(t *testing.T) {
	base := stageDir(t)
	old, newDir := filepath.Join(base, "old-projects"), filepath.Join(base, "new-projects")
	src := filepath.Join(old, "k", "sid.jsonl")
	write(t, src, "ordinary transcript")
	secret := filepath.Join(base, "credential")
	write(t, secret, "sensitive value")
	injected := "cat() { rm -f " + herdr.ShQuote(src) + "; ln -s " + herdr.ShQuote(secret) + " " + herdr.ShQuote(src) + "; command cat \"$@\"; }\n" +
		remoteStageScript(old, newDir, "k", "sid.jsonl", nil)
	if out := runScript(t, injected, ""); !strings.Contains(out, "AM_STAGED") {
		t.Fatal(out)
	}
	if read(t, filepath.Join(newDir, "k", "sid.jsonl")) != "ordinary transcript" {
		t.Fatal("TOCTOU swap must keep reading the opened fd")
	}
}

func TestAMissingSourceFileReportsMissingAndCreatesNothing(t *testing.T) {
	base := stageDir(t)
	old, newDir := filepath.Join(base, "old-projects"), filepath.Join(base, "new-projects")
	if out := runScript(t, remoteStageScript(old, newDir, "cwd-key", "sid.jsonl", nil), ""); !strings.Contains(out, "AM_MISSING") {
		t.Fatal(out)
	}
	if exists(newDir) {
		t.Fatal("missing source must not create destination")
	}
}

func TestAnUnmakeableDestinationReportsMkdirFailed(t *testing.T) {
	base := stageDir(t)
	old := filepath.Join(base, "old-projects")
	write(t, filepath.Join(old, "cwd-key", "sid.jsonl"), "hello")
	blocker := filepath.Join(base, "blocker")
	write(t, blocker, "this is a file, not a directory")
	if out := runScript(t, remoteStageScript(old, filepath.Join(blocker, "projects"), "cwd-key", "sid.jsonl", nil), ""); !strings.Contains(out, "AM_MKDIR_FAILED") {
		t.Fatal(out)
	}
}

func TestAProjectDirWhoseNameStartsWithADashIsStillStaged(t *testing.T) {
	base := stageDir(t)
	cwd := "-Users-me-project"
	old, newDir := filepath.Join(base, "old-projects"), filepath.Join(base, "new-projects")
	write(t, filepath.Join(old, cwd, "sid.jsonl"), "hello")
	if out := runScript(t, remoteStageScript(old, newDir, cwd, "sid.jsonl", nil), ""); !strings.Contains(out, "AM_STAGED") {
		t.Fatal(out)
	}
	if read(t, filepath.Join(newDir, cwd, "sid.jsonl")) != "hello" {
		t.Fatal("content")
	}
}

func TestShellMetacharactersInADirectoryNameAreNotExecuted(t *testing.T) {
	base := stageDir(t)
	weird := "it's-$(printf pwned)-cwd"
	old, newDir := filepath.Join(base, "old-projects"), filepath.Join(base, "new-projects")
	write(t, filepath.Join(old, weird, "sid.jsonl"), "hello")
	if out := runScript(t, remoteStageScript(old, newDir, weird, "sid.jsonl", nil), ""); !strings.Contains(out, "AM_STAGED") {
		t.Fatal(out)
	}
	if read(t, filepath.Join(newDir, weird, "sid.jsonl")) != "hello" {
		t.Fatal("content")
	}
}
