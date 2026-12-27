package admin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var bg = context.Background()

func mustWrite(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestResolveFolderNormalAndPhysical(t *testing.T) {
	r := makeTestRemoteSite(t, "host-resolve-1")
	res, err := ResolveFolder(bg, r.site.Conn, r.site.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if res.Physical != r.site.Workspace || !res.OwnedByMe || res.HomePhysical == "" {
		t.Fatalf("%+v", res)
	}
}

func TestResolveFolderSymlinkIsUntrusted(t *testing.T) {
	r := makeTestRemoteSite(t, "host-resolve-2")
	real := filepath.Join(r.scratch, "real-folder")
	sym := filepath.Join(r.scratch, "sym-folder")
	mustMkdir(t, real)
	if err := os.Symlink(real, sym); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveFolder(bg, r.site.Conn, sym); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("got %v", err)
	}
}

func TestResolveFolderNotFound(t *testing.T) {
	r := makeTestRemoteSite(t, "host-resolve-3")
	if _, err := ResolveFolder(bg, r.site.Conn, filepath.Join(r.scratch, "does-not-exist")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestCreateFolderNormalAndExists(t *testing.T) {
	r := makeTestRemoteSite(t, "host-create-1")
	root := filepath.Join(r.scratch, "new-bots")
	created, err := CreateFolder(bg, r.site.Conn, root, "bot-a")
	if err != nil || !strings.HasSuffix(created, "bot-a") || !isDir(created) {
		t.Fatalf("%q %v", created, err)
	}
	if _, err := CreateFolder(bg, r.site.Conn, root, "bot-a"); !errors.Is(err, ErrExists) {
		t.Fatalf("got %v", err)
	}
}

func TestRemoveCreatedFolderOnlyRmdirInboxAndSelf(t *testing.T) {
	r := makeTestRemoteSite(t, "host-rm-1")
	mustMkdir(t, filepath.Join(r.site.Workspace, "inbox"))
	if err := r.site.RemoveCreatedFolder(bg); err != nil {
		t.Fatal(err)
	}
	if exists(r.site.Workspace) {
		t.Fatal("workspace must be gone")
	}
	r2 := makeTestRemoteSite(t, "host-rm-2")
	file := filepath.Join(r2.site.Workspace, "keep.txt")
	mustWrite(t, file, []byte("content"))
	if err := r2.site.RemoveCreatedFolder(bg); err != nil {
		t.Fatal(err)
	}
	if !exists(r2.site.Workspace) || !exists(file) {
		t.Fatal("non-empty folder must stay")
	}
}

func TestEnsureInboxNormalAndFolderMissing(t *testing.T) {
	r := makeTestRemoteSite(t, "host-inbox-1")
	if err := r.site.EnsureInbox(bg); err != nil {
		t.Fatal(err)
	}
	if !isDir(filepath.Join(r.site.Workspace, "inbox")) {
		t.Fatal("inbox missing")
	}
	if err := os.RemoveAll(r.site.Workspace); err != nil {
		t.Fatal(err)
	}
	if err := r.site.EnsureInbox(bg); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestEnsureInboxSymlinkIsUntrusted(t *testing.T) {
	r := makeTestRemoteSite(t, "host-inbox-2")
	outside := filepath.Join(r.scratch, "outside")
	mustMkdir(t, outside)
	if err := os.Symlink(outside, filepath.Join(r.site.Workspace, "inbox")); err != nil {
		t.Fatal(err)
	}
	if err := r.site.EnsureInbox(bg); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("got %v", err)
	}
}

func TestInstructionsNormalAndLimits(t *testing.T) {
	r := makeTestRemoteSite(t, "host-instructions-1")
	ws := r.site.Workspace
	mustWrite(t, filepath.Join(ws, "CLAUDE.md"), []byte("instructions for claude"))
	mustMkdir(t, filepath.Join(ws, "memory"))
	mustWrite(t, filepath.Join(ws, "memory/MEMORY.md"), []byte("memory index"))
	mustWrite(t, filepath.Join(ws, "memory/user.md"), []byte("user details"))
	text, err := r.site.Instructions(bg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"instructions for claude", "memory index", "user details"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
}

func TestInstructionsSymlinkIgnored(t *testing.T) {
	r := makeTestRemoteSite(t, "host-instructions-2")
	secret := filepath.Join(r.scratch, "secret.txt")
	mustWrite(t, secret, []byte("super-secret"))
	if err := os.Symlink(secret, filepath.Join(r.site.Workspace, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	text, err := r.site.Instructions(bg)
	if err != nil || strings.Contains(text, "super-secret") {
		t.Fatalf("%q %v", text, err)
	}
}

func TestWritePrivateFilesNormalAndShaVerification(t *testing.T) {
	r := makeTestRemoteSite(t, "host-write-1")
	dir := filepath.Join(r.scratch, "settings-dir")
	files := []PrivateFile{{"claude-settings.json", []byte(`{"key": 123}`)}, {"share-system-prompt.md", []byte("system prompt")}}
	if err := WritePrivateFiles(bg, r.site.Conn, dir, files); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		got, err := os.ReadFile(filepath.Join(dir, f.Name))
		if err != nil || !bytes.Equal(got, f.Data) {
			t.Fatalf("%s: %q %v", f.Name, got, err)
		}
		st, _ := os.Stat(filepath.Join(dir, f.Name))
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v", f.Name, st.Mode())
		}
	}
	bad := []byte("AM_RFS1\nHASH 10\nx\tdeadbeef\nAM_RFS_DONE\n")
	if err := ParseWritePrivateFiles(bad, files); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("mismatched hash must be untrusted, got %v", err)
	}
}

func TestMarkShareKeepLifecycle(t *testing.T) {
	r := makeTestRemoteSite(t, "host-keep-1")
	keep := filepath.Join(r.site.Outbox, ".am-share-keep")
	if err := r.site.MarkShareKeep(bg, true); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(keep); err != nil || !st.Mode().IsRegular() {
		t.Fatal("keep mark missing")
	}
	if err := r.site.MarkShareKeep(bg, false); err != nil {
		t.Fatal(err)
	}
	if exists(keep) {
		t.Fatal("keep mark must be gone")
	}
}

func TestMarkShareKeepDoesNotWriteThroughASymlinkedMark(t *testing.T) {
	r := makeTestRemoteSite(t, "host-keep-2")
	canary := filepath.Join(r.scratch, "canary")
	mustWrite(t, canary, []byte("CANARY"))
	keep := filepath.Join(r.site.Outbox, ".am-share-keep")
	if err := os.Symlink(canary, keep); err != nil {
		t.Fatal(err)
	}
	if err := r.site.MarkShareKeep(bg, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(canary); string(got) != "CANARY" {
		t.Fatalf("canary changed: %q", got)
	}
	if st, err := os.Lstat(keep); err != nil || !st.Mode().IsRegular() {
		t.Fatal("keep mark must be a fresh regular file")
	}
}

func TestInboxWriteNormalAndQuota(t *testing.T) {
	r := makeTestRemoteSite(t, "host-inbox-write-1")
	if err := r.site.EnsureInbox(bg); err != nil {
		t.Fatal(err)
	}
	if err := r.site.InboxWrite(bg, "file1.png", []byte("image-data"), 1000, 10); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(r.site.Workspace, "inbox/file1.png")); string(got) != "image-data" {
		t.Fatalf("%q", got)
	}
	if err := r.site.InboxWrite(bg, "file2.png", []byte("too-big-data"), 15, 10); !errors.Is(err, ErrInboxFull) {
		t.Fatalf("got %v", err)
	}
}

func TestInboxWriteDanglingSymlinkRefused(t *testing.T) {
	r := makeTestRemoteSite(t, "host-inbox-write-2")
	if err := r.site.EnsureInbox(bg); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(r.scratch, "non-existent"), filepath.Join(r.site.Workspace, "inbox/dangling.png")); err != nil {
		t.Fatal(err)
	}
	if err := r.site.InboxWrite(bg, "dangling.png", []byte("data"), 1000, 10); !errors.Is(err, ErrInboxUnavailable) {
		t.Fatalf("got %v", err)
	}
	if exists(filepath.Join(r.scratch, "non-existent")) {
		t.Fatal("write followed the dangling symlink")
	}
}

func TestInboxWriteNeverFollowsANameSwappedAfterTheIdentityCheck(t *testing.T) {
	r := makeTestRemoteSite(t, "host-inbox-race-1")
	if err := r.site.EnsureInbox(bg); err != nil {
		t.Fatal(err)
	}
	canary := filepath.Join(r.scratch, "canary.txt")
	mustWrite(t, canary, []byte("CANARY"))
	q := shQuote(canary)
	name := "upload.bin"
	written := filepath.Join(r.site.Workspace, "inbox", name)

	if err := r.site.inboxWriteWith(bg, name, []byte("PAYLOAD"), 1000, 10, `rm -f "$N"; ln -s `+q+` "$N"`); !errors.Is(err, ErrInboxUnavailable) {
		t.Fatalf("symlink race: %v", err)
	}
	if got, _ := os.ReadFile(canary); string(got) != "CANARY" {
		t.Fatal("symlink let the write escape")
	}
	if st, err := os.Lstat(written); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatal("attacker symlink must be left alone")
	}
	os.Remove(written)

	if err := r.site.inboxWriteWith(bg, name, []byte("PAYLOAD"), 1000, 10, `rm -f "$N"; ln `+q+` "$N"`); !errors.Is(err, ErrInboxUnavailable) {
		t.Fatalf("hardlink race: %v", err)
	}
	if got, _ := os.ReadFile(canary); string(got) != "CANARY" {
		t.Fatal("hardlink let the write change the canary")
	}
	os.Remove(written)

	if err := r.site.inboxWriteWith(bg, name, []byte("PAYLOAD"), 1000, 10, `mv "$N" "$N.moved"; printf attacker > "$N"`); !errors.Is(err, ErrInboxUnavailable) {
		t.Fatalf("rename race: %v", err)
	}
	if got, _ := os.ReadFile(canary); string(got) != "CANARY" {
		t.Fatal("canary changed")
	}
	if got, _ := os.ReadFile(written); string(got) != "attacker" {
		t.Fatalf("cleanup must not touch the swapped-in file: %q", got)
	}
}

func TestInboxHasMultipleQueries(t *testing.T) {
	r := makeTestRemoteSite(t, "host-has-1")
	if err := r.site.EnsureInbox(bg); err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(r.site.Workspace, "inbox")
	mustWrite(t, filepath.Join(inbox, "a.png"), []byte("1"))
	mustWrite(t, filepath.Join(inbox, "b.png"), []byte("2"))
	got, err := r.site.InboxHas(bg, []string{"a.png", "ghost.png", "b.png"})
	if err != nil || fmt.Sprint(got) != "[true false true]" {
		t.Fatalf("%v %v", got, err)
	}
}

func TestOutboxListNormalAndSymlinkRejected(t *testing.T) {
	r := makeTestRemoteSite(t, "host-list-1")
	mustWrite(t, filepath.Join(r.site.Outbox, "report.pdf"), []byte("%PDF-1.4"))
	mustWrite(t, filepath.Join(r.site.Outbox, ".hidden"), []byte("secret"))
	outside := filepath.Join(r.scratch, "outside.txt")
	mustWrite(t, outside, []byte("x"))
	if err := os.Symlink(outside, filepath.Join(r.site.Outbox, "link.txt")); err != nil {
		t.Fatal(err)
	}
	list, err := r.site.OutboxList(bg, 100)
	if err != nil || len(list) != 1 || list[0].Name != "report.pdf" || list[0].JSON()["kept"] != true {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestOutboxStreamAndRead(t *testing.T) {
	r := makeTestRemoteSite(t, "host-stream-1")
	data := []byte("Hello, stream and read test!")
	mustWrite(t, filepath.Join(r.site.Outbox, "test.txt"), data)
	read, err := r.site.OutboxRead(bg, "test.txt", 100)
	if err != nil || read.Name != "test.txt" || !bytes.Equal(read.Data, data) {
		t.Fatalf("%+v %v", read, err)
	}
	f, err := r.site.OutboxStream(bg, "test.txt", 100)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Len != uint64(len(data)) || !bytes.Equal(f.Head, data) {
		t.Fatalf("%d %q", f.Len, f.Head)
	}
}

func TestOutboxReadHardlinkBlocked(t *testing.T) {
	r := makeTestRemoteSite(t, "host-hardlink-1")
	f1 := filepath.Join(r.site.Outbox, "f1.txt")
	mustWrite(t, f1, []byte("hardlink-content"))
	if err := os.Link(f1, filepath.Join(r.site.Outbox, "f2.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.site.OutboxRead(bg, "f1.txt", 100); !errors.Is(err, ErrFileUnavailable) {
		t.Fatalf("got %v", err)
	}
}

func requirePython(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed: the photo scripts fall back to not_found")
	}
}

func TestPhotoStatsAndFetch(t *testing.T) {
	requirePython(t)
	r := makeTestRemoteSite(t, "host-photo-1")
	inbox := filepath.Join(r.site.Workspace, "inbox")
	mustMkdir(t, inbox)
	mustWrite(t, filepath.Join(inbox, "photo1.jpg"), []byte("jpg-bytes-1"))
	rels := [][]string{{"inbox", "photo1.jpg"}}
	stats, err := r.site.PhotoStats(bg, rels)
	if err != nil || stats[0] == nil || stats[0].Size != 11 {
		t.Fatalf("%v %v", stats, err)
	}
	got, err := r.site.PhotoFetch(bg, rels, 100, 200)
	if err != nil || string(got[0].Data) != "jpg-bytes-1" || got[0].Err != "" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestMeasureCalculatesAndIgnoresKeepMark(t *testing.T) {
	r := makeTestRemoteSite(t, "host-measure-1")
	mustWrite(t, filepath.Join(r.site.Workspace, "f.txt"), []byte("12345"))
	mustWrite(t, filepath.Join(r.site.Outbox, ".am-share-keep"), []byte("keep"))
	m, err := r.site.Measure(bg)
	if err != nil || m.WorkspaceBytes == 0 || m.Files != 1 {
		t.Fatalf("%+v %v", m, err)
	}
}

func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
}

func TestMeasureFailsClosedWhenWorkspaceOrOutboxHasUnreadableDescendant(t *testing.T) {
	skipIfRoot(t)
	r := makeTestRemoteSite(t, "host-measure-unreadable-1")
	ws, ob := r.site.Workspace, r.site.Outbox
	mustWrite(t, filepath.Join(ws, "ok.txt"), []byte("readable"))
	mustWrite(t, filepath.Join(ob, "out.txt"), []byte("outbox-ok"))
	m, err := r.site.Measure(bg)
	if err != nil || m.Truncated || m.Full() || m.Files != 2 {
		t.Fatalf("%+v %v", m, err)
	}
	privWS := filepath.Join(ws, "private_ws")
	mustMkdir(t, privWS)
	mustWrite(t, filepath.Join(privWS, "large.bin"), make([]byte, 1024*1024))
	os.Chmod(privWS, 0)
	t.Cleanup(func() { os.Chmod(privWS, 0o700) })
	if _, err := r.site.Measure(bg); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("workspace: %v", err)
	}
	os.Chmod(privWS, 0o700)
	privOB := filepath.Join(ob, "private_ob")
	mustMkdir(t, privOB)
	mustWrite(t, filepath.Join(privOB, "secret.bin"), []byte("secret"))
	os.Chmod(privOB, 0)
	t.Cleanup(func() { os.Chmod(privOB, 0o700) })
	if _, err := r.site.Measure(bg); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("outbox: %v", err)
	}
	os.Chmod(privOB, 0o700)
	m, err = r.site.Measure(bg)
	if err != nil || m.Truncated || m.Full() {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestMeasureFailsClosedWhenPermissionsChangeBetweenDuAndFind(t *testing.T) {
	skipIfRoot(t)
	r := makeTestRemoteSite(t, "host-measure-race-1")
	sub := filepath.Join(r.site.Workspace, "sub")
	mustMkdir(t, sub)
	mustWrite(t, filepath.Join(sub, "f.txt"), []byte("file-content"))
	t.Cleanup(func() { os.Chmod(sub, 0o700) })
	if _, err := r.site.measureWith(bg, "chmod 000 sub 2>/dev/null || true"); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("got %v", err)
	}
}

func TestPruneOutboxPolicy(t *testing.T) {
	r := makeTestRemoteSite(t, "host-prune-1")
	mustWrite(t, filepath.Join(r.site.Outbox, ".am-share-keep"), []byte("keep"))
	mustWrite(t, filepath.Join(r.site.Outbox, "f1.txt"), []byte("file1"))
	n, err := r.site.PruneOutbox(bg, 14, 1000, 100)
	if err != nil || n != 0 || !exists(filepath.Join(r.site.Outbox, ".am-share-keep")) || !exists(filepath.Join(r.site.Outbox, "f1.txt")) {
		t.Fatalf("%d %v", n, err)
	}
}

func TestPruneOutboxIgnoresLinesForgedThroughANewlineInADirectoryName(t *testing.T) {
	r := makeTestRemoteSite(t, "host-prune-2")
	outside := filepath.Join(r.scratch, "outside.txt")
	mustWrite(t, outside, []byte("keep me"))
	mustWrite(t, filepath.Join(r.site.Outbox, "f1.txt"), []byte("file1"))
	forged := filepath.Join(r.site.Outbox, "x\n9999999999 999999999999 "+outside)
	if err := os.MkdirAll(filepath.Dir(forged), 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, forged, []byte("bait"))
	n, err := r.site.PruneOutbox(bg, 14, 1000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !exists(outside) {
		t.Fatal("a file outside the outbox was removed")
	}
	if !exists(filepath.Join(r.site.Outbox, "f1.txt")) {
		t.Fatal("an ordinary outbox file within the caps was removed")
	}
	if exists(forged) || n != 1 {
		t.Fatalf("the file under the newline directory should be the only one removed: n=%d still=%v", n, exists(forged))
	}
}

func TestProtocolFramingFailClosed(t *testing.T) {
	if _, err := ParseRFSFrames([]byte("AM_RFS1\nPATH 4\n/abc\n"), []string{"PATH"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("incomplete: %v", err)
	}
	if _, err := ParseRFSFrames([]byte("AM_RFS1\nPATH 10\n/abc\nAM_RFS_DONE\n"), []string{"PATH"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("bad len: %v", err)
	}
	if _, err := ParseRFSFrames([]byte("AM_RFS1\nEVIL 4\n/abc\nAM_RFS_DONE\n"), []string{"PATH"}); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("unknown tag: %v", err)
	}
	if _, err := ParseRFSFrames([]byte("garbage\n"), nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no header: %v", err)
	}
	if _, err := ParseRFSFrames([]byte("AM_RFS1\nAM_RFS_DONE\ntrailing"), nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("trailing garbage after done: %v", err)
	}
	if _, err := ParseRFSFrames([]byte("AM_RFS1\nOK 0 extra\n\nAM_RFS_DONE\n"), []string{"OK"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("extra field: %v", err)
	}
	if fr, err := ParseRFSFrames([]byte("AM_RFS1\r\nOK 2\r\nhi\r\nAM_RFS_DONE\r\n"), []string{"OK"}); err != nil || len(fr) != 1 || string(fr[0].Data) != "hi" {
		t.Fatalf("crlf: %v %v", fr, err)
	}
}

func TestHostSlotsLimitAndDownloadRejection(t *testing.T) {
	host := "host-slots-test"
	var held []*Permit
	for i := 0; i < 4; i++ {
		p, err := AcquireSlot(bg, host, 100*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, p)
	}
	if _, ok := HostSlot(host).TryAcquire(); ok {
		t.Fatal("fifth try must fail")
	}
	if _, err := AcquireSlot(bg, host, 50*time.Millisecond); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	for _, p := range held {
		p.Release()
		p.Release()
	}
	p, err := AcquireSlot(bg, host, 50*time.Millisecond)
	if err != nil {
		t.Fatal("double release must not leak a slot either way")
	}
	p.Release()
}

func TestMacosLocalBsdHelpersCheck(t *testing.T) {
	s := ScriptCommonHeader()
	for _, w := range []string{"am_same", "am_singlelink", "am_enter_dir"} {
		if !strings.Contains(s, w) {
			t.Fatal(w)
		}
	}
}

func outboxFrames(lines ...string) []byte {
	out := RFSVersionTag + "\n"
	for _, l := range lines {
		out += fmt.Sprintf("ENTRY %d\n%s\n", len(l), l)
	}
	return []byte(out + RFSDoneTag + "\n")
}

func TestRemoteOutboxWithholdsUppercaseSecretNames(t *testing.T) {
	list, err := ParseOutboxList(outboxFrames("10 1 1\t00\tID_RSA", "10 1 1\t00\tKey.PEM", "10 1 1\t00\tAUTH.JSON", "10 1 1\t00\tok.txt"), 0)
	if err != nil || len(list) != 1 || list[0].Name != "ok.txt" {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestRemoteOutboxDownloadRefusesUppercaseSecretNames(t *testing.T) {
	r := makeTestRemoteSite(t, "host-upper-secret-1")
	mustWrite(t, filepath.Join(r.site.Outbox, "SECRET.PEM"), []byte("hi"))
	if _, err := r.site.OutboxStream(bg, "SECRET.PEM", 100); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("stream %v", err)
	}
	if _, err := r.site.OutboxRead(bg, "SECRET.PEM", 100); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("read %v", err)
	}
}

func TestRemoteInstructionsSurviveACutMultibyteChar(t *testing.T) {
	r := makeTestRemoteSite(t, "host-instr-utf8-1")
	mustWrite(t, filepath.Join(r.site.Workspace, "CLAUDE.md"), []byte(strings.Repeat("中", 12000)))
	s, err := r.site.Instructions(bg)
	if err != nil || !strings.Contains(s, "中中中") || strings.ContainsRune(s, '�') {
		t.Fatalf("%v replacement=%v", err, strings.ContainsRune(s, '�'))
	}
}

func TestRemoteOutboxReadReturnsNonUTF8BytesVerbatim(t *testing.T) {
	r := makeTestRemoteSite(t, "host-read-nonutf8-1")
	mustWrite(t, filepath.Join(r.site.Outbox, "bad.svg"), []byte("<svg>\xff</svg>"))
	got, err := r.site.OutboxRead(bg, "bad.svg", 1<<20)
	if err != nil || string(got.Data) != "<svg>\xff</svg>" {
		t.Fatalf("%q %v", got.Data, err)
	}
}

func TestRemoteOutboxListSkipsOnlyTheNonUTF8Name(t *testing.T) {
	r := makeTestRemoteSite(t, "host-list-nonutf8-1")
	mustWrite(t, filepath.Join(r.site.Outbox, "ok.txt"), []byte("ok"))
	if err := os.WriteFile(filepath.Join(r.site.Outbox, "bad\xff.txt"), []byte("x"), 0o600); err != nil {
		t.Logf("filesystem refuses non-UTF-8 names: %v", err)
	}
	list, err := r.site.OutboxList(bg, 1000)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range list {
		names = append(names, e.Name)
	}
	if !strings.Contains(strings.Join(names, ","), "ok.txt") || strings.Contains(strings.Join(names, ","), "bad") {
		t.Fatalf("%v", names)
	}
}

func TestRemotePhotoFetchStopsAtTheTotalBeforeSending(t *testing.T) {
	requirePython(t)
	r := makeTestRemoteSite(t, "host-photo-total-1")
	inbox := filepath.Join(r.site.Workspace, "inbox")
	mustMkdir(t, inbox)
	rels := [][]string{}
	for _, n := range []string{"a.jpg", "b.jpg", "c.jpg"} {
		mustWrite(t, filepath.Join(inbox, n), bytes.Repeat([]byte("x"), 3000))
		rels = append(rels, []string{"inbox", n})
	}
	got, err := r.site.PhotoFetch(bg, rels, 5000, 7000)
	if err != nil || len(got[0].Data) != 3000 || len(got[1].Data) != 3000 || got[2].Err != "source_too_large" {
		t.Fatalf("%v", err)
	}
	out, _ := r.tr.run(PhotoFetchScript(r.site.Workspace, rels, 5000, 7000), nil)
	if len(out) >= 7000+256 {
		t.Fatalf("stdout %d bytes; the third photo must not be sent", len(out))
	}
}

func TestRemoteOutboxListCarriesAnOpaqueVersion(t *testing.T) {
	frames := "AM_RFS1\n" + entryFrame("10 100 100 42 100.000000001 100.000000002\t00\ta.svg") + entryFrame("10 100 100\t00\tb.svg") + "AM_RFS_DONE\n"
	list, err := ParseOutboxList([]byte(frames), 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range list {
		got[e.Name] = e.Version
	}
	if got["a.svg"] != "42-10-100.000000001-100.000000002" || got["b.svg"] != "" {
		t.Fatalf("%v", got)
	}
}

func entryFrame(p string) string { return fmt.Sprintf("ENTRY %d\n%s\n", len(p), p) }

func TestRemoteOutboxListVersionChangesOnSameSecondRewrite(t *testing.T) {
	r := makeTestRemoteSite(t, "host-version-1")
	p := filepath.Join(r.site.Outbox, "a.svg")
	mustWrite(t, p, []byte("<svg>one</svg>"))
	before, err := r.site.OutboxList(bg, 100)
	if err != nil || before[0].Version == "" {
		t.Fatalf("%+v %v", before, err)
	}
	os.Remove(p)
	mustWrite(t, p, []byte("<svg>two</svg>"))
	after, err := r.site.OutboxList(bg, 100)
	if err != nil || after[0].Version == before[0].Version {
		t.Fatalf("%+v / %+v %v", before, after, err)
	}
}

func TestRemoteDownloadsLeaveASlotForOtherShareOps(t *testing.T) {
	r := makeTestRemoteSite(t, "host-reserve-1")
	mustWrite(t, filepath.Join(r.site.Outbox, "big.bin"), bytes.Repeat([]byte{7}, 4096))
	var held []*RemoteFile
	for i := 0; i < HostShareSlots-HostStreamReserve; i++ {
		f, err := r.site.OutboxStream(bg, "big.bin", 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, f)
	}
	if _, err := r.site.OutboxStream(bg, "big.bin", 1<<20); !errors.Is(err, ErrFileBusy) {
		t.Fatalf("got %v", err)
	}
	ctx, cancel := context.WithTimeout(bg, TimeoutQuick/2)
	defer cancel()
	if _, err := r.site.OutboxList(ctx, 100); err != nil {
		t.Fatalf("listing must not be blocked by downloads: %v", err)
	}
	for _, f := range held {
		f.Close()
	}
}

func TestConcurrentRemoteDownloadsBoundedToStreamReserve(t *testing.T) {
	r := makeTestRemoteSite(t, "host-concurrent-reserve-1")
	data := bytes.Repeat([]byte{9}, 4096)
	mustWrite(t, filepath.Join(r.site.Outbox, "concurrent.bin"), data)
	streamTransport := &scriptedTransport{inner: r.tr}
	streamTransport.override = func(script string) ([]byte, error, bool) {
		if !strings.Contains(script, `head -c "$sz" <&3`) {
			return nil, nil, false
		}
		out := append([]byte(fmt.Sprintf("%s\nFILE %d\n", RFSVersionTag, len(data))), data...)
		return out, nil, true
	}
	r.site.Conn.IO = streamTransport
	var wg sync.WaitGroup
	start := make(chan struct{})
	ready := make(chan struct{}, 4)
	type res struct {
		f   *RemoteFile
		err error
	}
	results := make(chan res, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ready <- struct{}{}
			<-start
			f, err := r.site.OutboxStream(bg, "concurrent.bin", 1<<20)
			results <- res{f, err}
		}()
	}
	for i := 0; i < 4; i++ {
		<-ready
	}
	close(start)
	wg.Wait()
	close(results)
	ok, busy := 0, 0
	var open []*RemoteFile
	defer func() {
		for _, f := range open {
			f.Close()
		}
	}()
	for x := range results {
		switch {
		case x.err == nil:
			ok++
			open = append(open, x.f)
		case errors.Is(x.err, ErrFileBusy):
			busy++
		default:
			t.Fatalf("unexpected %v", x.err)
		}
	}
	if ok != HostShareSlots-HostStreamReserve || busy != 1 {
		t.Fatalf("ok=%d busy=%d", ok, busy)
	}
	ctx, cancel := context.WithTimeout(bg, TimeoutQuick/2)
	defer cancel()
	if _, err := r.site.OutboxList(ctx, 100); err != nil {
		t.Fatal(err)
	}
}

func TestResolveFolderLengthIsBytesUnderAUTF8Bash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	tmp := t.TempDir()
	target := filepath.Join(tmp, "中文資料夾")
	mustMkdir(t, target)
	cmd := exec.Command(bash, "--posix", "-c", ResolveFolderScript(target, "", false))
	cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8", "HOME="+tmp)
	out, _ := cmd.Output()
	r, err := ParseResolveFolder(out)
	if err != nil || !strings.HasSuffix(r.Physical, "中文資料夾") {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestRemotePhotoFdBoundTraversalPreventsSymlinkSwapAndHardlink(t *testing.T) {
	requirePython(t)
	r := makeTestRemoteSite(t, "host-photo-fd-1")
	ws := r.site.Workspace
	outside := filepath.Join(r.scratch, "outside")
	mustMkdir(t, outside)
	canary := filepath.Join(outside, "canary.png")
	mustWrite(t, canary, []byte("CANARY_SECRET_BYTES"))
	mustMkdir(t, filepath.Join(ws, "photos/2026"))
	mustWrite(t, filepath.Join(ws, "photos/2026/pic.png"), []byte("nested-ok-bytes"))
	os.Symlink(outside, filepath.Join(ws, "sym_dir"))
	mustMkdir(t, filepath.Join(ws, "nested_sym"))
	os.Symlink(outside, filepath.Join(ws, "nested_sym/sub"))
	os.Symlink(canary, filepath.Join(ws, "sym_leaf.png"))
	mustWrite(t, filepath.Join(ws, "hardlink1.png"), []byte("hardlink-bytes"))
	os.Link(filepath.Join(ws, "hardlink1.png"), filepath.Join(ws, "hardlink2.png"))
	rels := [][]string{{"photos", "2026", "pic.png"}, {"sym_dir", "canary.png"}, {"nested_sym", "sub", "canary.png"}, {"sym_leaf.png"}, {"hardlink1.png"}}
	stats, err := r.site.PhotoStats(bg, rels)
	if err != nil || stats[0] == nil || stats[0].Size != 15 {
		t.Fatalf("%v %v", stats, err)
	}
	for i := 1; i < 5; i++ {
		if stats[i] != nil {
			t.Fatalf("rel %v must be refused", rels[i])
		}
	}
	got, err := r.site.PhotoFetch(bg, rels, 100, 200)
	if err != nil || string(got[0].Data) != "nested-ok-bytes" {
		t.Fatalf("%v", err)
	}
	for i := 1; i < 5; i++ {
		if got[i].Err != "not_found" || got[i].Data != nil {
			t.Fatalf("rel %v: %+v", rels[i], got[i])
		}
	}
}

func TestAPhotoThatChangedWhileReadingIsNotAPermanentNotFound(t *testing.T) {
	p := "0\tERR\tchanged"
	got, err := ParsePhotoFetch([]byte(fmt.Sprintf("AM_RFS1\nPHOTO %d\n%s\nAM_RFS_DONE\n", len(p), p)), [][]string{{"inbox", "a.jpg"}}, 1<<20, 1<<20)
	if err != nil || got[0].Err != "read_failed" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestParsePhotoStatsSubsecondGnuAndBsdFormats(t *testing.T) {
	for p, want := range map[string]int64{
		"0\t42 100 1700000000123456789":  1700000000123456789,
		"0\t42 100 1700000000.123456789": 1700000000123456789,
		"0\t42 100 1700000000.5":         1700000000500000000,
	} {
		stats, err := ParsePhotoStats([]byte(fmt.Sprintf("AM_RFS1\nSTAT %d\n%s\nAM_RFS_DONE\n", len(p), p)), 1)
		if err != nil || stats[0] == nil || stats[0].MtimeNS != want {
			t.Fatalf("%q: %v %v", p, stats, err)
		}
	}
}

func TestTheLocalShFakeSurvivesAScriptThatExitsBeforeReadingStdin(t *testing.T) {
	r := makeTestRemoteSite(t, "host-epipe-1")
	out, err := r.site.Conn.ExecStdin(bg, "printf done; exit 0", make([]byte, 1<<20), 30*time.Second)
	if err != nil || string(out) != "done" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestShareScriptsLookForLsofWhereMacosKeepsIt(t *testing.T) {
	if !strings.Contains(OutboxListScript("/Users/u/.config/agents-manager/outbox/B1"), "lsof_bin='/usr/sbin/lsof'") {
		t.Fatal("lsof path")
	}
}

func TestSupersededAuthorityRefusesEveryRemoteOp(t *testing.T) {
	r := makeTestRemoteSite(t, "host-superseded-1")
	r.auth.current.Store(false)
	before := r.tr.calls.Load()
	if err := r.site.EnsureInbox(bg); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ensure_inbox %v", err)
	}
	if _, err := r.site.OutboxList(bg, 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("outbox_list %v", err)
	}
	if err := r.site.InboxWrite(bg, "a.png", []byte("x"), 100, 10); !errors.Is(err, ErrInboxUnavailable) {
		t.Fatalf("inbox_write %v", err)
	}
	if _, err := r.site.OutboxStream(bg, "a.txt", 10); !errors.Is(err, ErrFileUnavailable) {
		t.Fatalf("outbox_stream %v", err)
	}
	if err := PreflightRestricted(bg, r.site.Conn, "2.1.288"); !errors.Is(err, ErrPreflightUnreachable) {
		t.Fatalf("preflight %v", err)
	}
	if n := r.tr.calls.Load() - before; n != 0 {
		t.Fatalf("superseded authority still ran %d scripts", n)
	}
}

func TestUnwiredConnFailsClosed(t *testing.T) {
	site := &RemoteSite{Conn: &FencedConn{}, Host: "h"}
	if err := site.EnsureInbox(bg); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	var nilConn *FencedConn
	if nilConn.IsConnected() || nilConn.IsCurrentNow() {
		t.Fatal("nil conn must not look connected")
	}
	if _, err := (&FencedConn{}).Home(bg); err == nil {
		t.Fatal("unwired home must fail")
	}
}

func TestOutboxStreamBodyChecksTheFenceOnEveryRead(t *testing.T) {
	r := makeTestRemoteSite(t, "host-stream-fence-1")
	data := bytes.Repeat([]byte("0123456789"), 2000)
	mustWrite(t, filepath.Join(r.site.Outbox, "big.txt"), data)
	f, err := r.site.OutboxStream(bg, "big.txt", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 100)
	if n, err := f.Body.Read(buf); err != nil || n == 0 {
		t.Fatalf("first read %d %v", n, err)
	}
	r.auth.current.Store(false)
	if n, err := f.Body.Read(buf); !errors.Is(err, ErrSuperseded) || n != 0 {
		t.Fatalf("read after supersede must fail: %d %v", n, err)
	}
	r.auth.current.Store(true)
	if _, err := f.Body.Read(buf); !errors.Is(err, ErrSuperseded) {
		t.Fatalf("a failed body stays failed: %v", err)
	}
}
