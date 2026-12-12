//go:build unix

package bottrash

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, p string) {
	t.Helper()
	must(t, os.MkdirAll(p, 0o755))
}

func write(t *testing.T, p string, data []byte) {
	t.Helper()
	must(t, os.WriteFile(p, data, 0o644))
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	must(t, err)
	return string(b)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func isSymlink(t *testing.T, p string) bool {
	t.Helper()
	fi, err := os.Lstat(p)
	must(t, err)
	return fi.Mode()&os.ModeSymlink != 0
}

func gcCap(data string, keep time.Duration, max uint64) [2]int {
	a, b := GCWithCap(data, keep, max, KnownIn(data))
	return [2]int{a, b}
}

func seed(t *testing.T, data, bot string, ms uint64, n int) string {
	t.Helper()
	p := filepath.Join(Root(data), fmt.Sprintf("%s.%d", bot, ms))
	mkdir(t, p)
	write(t, filepath.Join(p, "blob"), bytes.Repeat([]byte("x"), n))
	return p
}

func moveIn(t *testing.T, data, bot, kind, dir string) string {
	t.Helper()
	to, moved, err := MoveInKind(data, bot, kind, dir)
	must(t, err)
	if !moved {
		t.Fatal("not moved")
	}
	return to
}

func restore(t *testing.T, data, bot, kind, dir string) (string, bool) {
	t.Helper()
	from, ok, err := RestoreKind(data, bot, kind, dir)
	must(t, err)
	return from, ok
}

func TestATrashedDirComesBackOnRestoreAndExpiresAfterKeep(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, "bots", "b1")
	mkdir(t, dir)
	write(t, filepath.Join(dir, "keep.txt"), []byte("x"))

	moved := moveIn(t, data, "b1", "", dir)
	if exists(dir) || !exists(filepath.Join(moved, "keep.txt")) {
		t.Fatal("dir was not moved into the trash")
	}
	if from, ok := restore(t, data, "b1", "", dir); !ok || from != moved {
		t.Fatalf("restore = %q %v", from, ok)
	}
	if read(t, filepath.Join(dir, "keep.txt")) != "x" {
		t.Fatal("content lost")
	}

	moveIn(t, data, "b1", "", dir)
	if n := GC(data, time.Hour); n != 0 {
		t.Fatalf("還沒過期：%d", n)
	}
	if n := GC(data, 0); n != 1 {
		t.Fatalf("gc = %d", n)
	}
	if _, ok := restore(t, data, "b1", "", dir); ok {
		t.Fatal("過期清掉之後沒得還原")
	}
}

func TestAMovedBotDirectorySymlinkCanBeFoundAndRestored(t *testing.T) {
	data := t.TempDir()
	target := filepath.Join(data, "target")
	mkdir(t, target)
	write(t, filepath.Join(target, "keep.txt"), []byte("target stays intact"))
	dir := filepath.Join(data, "bots", "b1")
	mkdir(t, filepath.Dir(dir))
	must(t, os.Symlink(target, dir))

	moved := moveIn(t, data, "b1", "", dir)
	if !isSymlink(t, moved) {
		t.Fatal("symlink entry must be moved as a symlink")
	}
	if got, ok := Latest(data, "b1", ""); !ok || got != moved {
		t.Fatalf("the moved entry is the latest bot backup: %q %v", got, ok)
	}
	if from, ok := restore(t, data, "b1", "", dir); !ok || from != moved {
		t.Fatalf("restore = %q %v", from, ok)
	}
	if !isSymlink(t, dir) {
		t.Fatal("restore preserves the symlink itself")
	}
	if read(t, filepath.Join(dir, "keep.txt")) != "target stays intact" {
		t.Fatal("target changed")
	}
}

func TestASymlinkWhereTheBotDirShouldBeIsNotTreatedAsARebuiltDirectory(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, "bots", "b1")
	mkdir(t, dir)
	write(t, filepath.Join(dir, "keep.txt"), []byte("secret"))
	moveIn(t, data, "b1", "", dir)

	outside := filepath.Join(data, "outside")
	mkdir(t, outside)
	write(t, filepath.Join(outside, "victim.txt"), []byte("keep-me"))
	must(t, os.Symlink(outside, dir))

	if _, ok := restore(t, data, "b1", "", dir); !ok {
		t.Fatal("a symlink is not a rebuilt bot directory")
	}
	if read(t, filepath.Join(dir, "keep.txt")) != "secret" || read(t, filepath.Join(outside, "victim.txt")) != "keep-me" {
		t.Fatal("content mismatch")
	}
	if exists(filepath.Join(outside, "keep.txt")) {
		t.Fatal("trash must not land inside the symlink target")
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		t.Fatal("restored entry must be a real directory")
	}

	moveIn(t, data, "b1", "", dir)
	mkdir(t, dir)
	write(t, filepath.Join(dir, "fresh.txt"), []byte("new"))
	if _, ok := restore(t, data, "b1", "", dir); ok {
		t.Fatal("a real directory is still not overwritten")
	}
	if read(t, filepath.Join(dir, "fresh.txt")) != "new" {
		t.Fatal("fresh content lost")
	}
}

func TestTheOldestEntriesGoFirstOnceTheTrashIsOverItsSizeCap(t *testing.T) {
	data := t.TempDir()
	now := NowMS()
	old := seed(t, data, "b1", now-3000, 4000)
	mid := seed(t, data, "b2", now-2000, 4000)
	fresh := seed(t, data, "b3", now-1000, 4000)

	if got := gcCap(data, time.Hour, 100_000); got != [2]int{0, 0} {
		t.Fatalf("gc = %v", got)
	}
	if !exists(old) || !exists(mid) || !exists(fresh) {
		t.Fatal("nothing should be removed under the cap")
	}
	if got := gcCap(data, time.Hour, 5000); got != [2]int{0, 2} {
		t.Fatalf("gc = %v", got)
	}
	if exists(old) || exists(mid) {
		t.Fatal("最舊的先清")
	}
	if !exists(fresh) {
		t.Fatal("最新那一份永遠留著")
	}
}

func TestExpiryRunsBeforeTheSizeCap(t *testing.T) {
	data := t.TempDir()
	now := NowMS()
	seed(t, data, "b1", now-10_000, 4000)
	mid := seed(t, data, "b2", now-2000, 4000)
	fresh := seed(t, data, "b3", now-1000, 4000)

	if got := gcCap(data, 5*time.Second, 5000); got != [2]int{1, 1} {
		t.Fatalf("gc = %v", got)
	}
	if exists(mid) || !exists(fresh) {
		t.Fatal("wrong entry evicted")
	}
	if n := len(Entries(data)); n != 1 {
		t.Fatalf("entries = %d", n)
	}
}

func TestEntriesWithUnparseableNamesAreNeverTouched(t *testing.T) {
	data := t.TempDir()
	mkdir(t, filepath.Join(Root(data), "not-a-trash-entry"))
	write(t, filepath.Join(Root(data), "README"), []byte("x"))

	if got := gcCap(data, 0, 0); got != [2]int{0, 0} {
		t.Fatalf("gc = %v", got)
	}
	if !exists(filepath.Join(Root(data), "not-a-trash-entry")) || !exists(filepath.Join(Root(data), "README")) {
		t.Fatal("alien entries were touched")
	}
}

func TestGCDoesNotFollowASymlinkedTrashRootOutsideTheDataDir(t *testing.T) {
	data, outside := t.TempDir(), t.TempDir()
	victim := filepath.Join(outside, "b1.1")
	mkdir(t, victim)
	write(t, filepath.Join(victim, "keep.txt"), []byte("outside data"))
	must(t, os.Symlink(outside, Root(data)))

	gcCap(data, 0, 0)

	if !exists(filepath.Join(victim, "keep.txt")) {
		t.Fatal("GC must never traverse the trash root symlink")
	}
}

func TestAttachmentsRideTheSameTrashLifecycleWithoutBeingMistakenForTheBotDir(t *testing.T) {
	data := t.TempDir()
	bots := filepath.Join(data, "bots", "B1")
	att := AttachmentsDir(data, "B1")
	mkdir(t, bots)
	mkdir(t, att)
	write(t, filepath.Join(bots, "config"), []byte("bot"))
	write(t, filepath.Join(att, "a.png"), []byte("img"))

	moveIn(t, data, "B1", "", bots)
	moveIn(t, data, "B1", Attachments, att)
	if exists(bots) || exists(att) {
		t.Fatal("兩個都要搬走")
	}
	if n := len(Entries(data)); n != 2 {
		t.Fatalf("兩份都要被 GC 看得到：%d", n)
	}

	restore(t, data, "B1", "", bots)
	if read(t, filepath.Join(bots, "config")) != "bot" {
		t.Fatal("bot dir restored wrong")
	}
	restore(t, data, "B1", Attachments, att)
	if read(t, filepath.Join(att, "a.png")) != "img" {
		t.Fatal("attachments restored wrong")
	}
}

func TestExpiredAttachmentEntriesAreCollectedLikeAnyOther(t *testing.T) {
	data := t.TempDir()
	att := AttachmentsDir(data, "B1")
	mkdir(t, att)
	write(t, filepath.Join(att, "a.png"), bytes.Repeat([]byte("x"), 32))
	moved := moveIn(t, data, "B1", Attachments, att)
	if !exists(moved) {
		t.Fatal("not moved")
	}
	if got := gcCap(data, 0, ^uint64(0)); got[0] != 1 {
		t.Fatalf("附件那份也要被過期清理收掉：%v", got)
	}
	if exists(moved) {
		t.Fatal("entry still there")
	}
}

func TestAnEntryBeingRemovedLeavesTheTrashNamespaceBeforeASingleFileIsDeleted(t *testing.T) {
	data := t.TempDir()
	entry := seed(t, data, "B1", NowMS()-1000, 32)
	if got, ok := Latest(data, "B1", ""); !ok || got != entry {
		t.Fatal("前提：還原撈得到它")
	}

	root, err := OpenRoot(data)
	must(t, err)
	defer root.Close()
	name, ok := TakeAside(root, filepath.Base(entry))
	if !ok {
		t.Fatal("gc 拿到了這一份")
	}
	staged := filepath.Join(Root(data), name)
	if !exists(filepath.Join(staged, "blob")) {
		t.Fatal("還沒刪任何東西")
	}
	if n := len(Entries(data)); n != 0 {
		t.Fatalf("回收區的帳看不到正在清的那一份：%d", n)
	}
	if _, ok := Latest(data, "B1", ""); ok {
		t.Fatal("還原也撈不到")
	}

	dir := filepath.Join(data, "bots", "B1")
	if _, ok := restore(t, data, "B1", "", dir); ok {
		t.Fatal("撈不到就是沒得還原")
	}
	if exists(dir) {
		t.Fatal("dir must not exist")
	}
}

func TestARestoreThatWinsTheRaceKeepsEveryFileAndTheGCRemovesNothing(t *testing.T) {
	data := t.TempDir()
	entry := seed(t, data, "B1", NowMS()-1000, 32)
	dir := filepath.Join(data, "bots", "B1")

	if from, ok := restore(t, data, "B1", "", dir); !ok || from != entry {
		t.Fatal("還原先到")
	}
	root, err := OpenRoot(data)
	must(t, err)
	defer root.Close()
	if Remove(root, filepath.Base(entry)) {
		t.Fatal("清理沒拿到那一份")
	}
	if len(read(t, filepath.Join(dir, "blob"))) != 32 {
		t.Fatal("還原回來的目錄一個位元組都沒少")
	}
}

func TestLeftoverDeletingEntriesFromACrashedSweepAreCollectedOnTheNextGC(t *testing.T) {
	data := t.TempDir()
	now := NowMS()
	entry := seed(t, data, "B1", now-1000, 16)
	root, err := OpenRoot(data)
	must(t, err)
	defer root.Close()
	name, ok := TakeAside(root, filepath.Base(entry))
	if !ok {
		t.Fatal("改名成功")
	}
	leftover := filepath.Join(Root(data), name)
	if !exists(leftover) || len(Entries(data)) != 0 {
		t.Fatal("前提：留下一份誰都看不到的殘骸")
	}

	keep := seed(t, data, "B2", now-500, 16)
	if got := gcCap(data, time.Hour, ^uint64(0)); got != [2]int{0, 0} {
		t.Fatalf("殘骸不算過期、也不算超量淘汰：%v", got)
	}
	if exists(leftover) {
		t.Fatal("殘骸收掉了")
	}
	if !exists(keep) {
		t.Fatal("沒過期的照樣留著")
	}
}

func TestDirSizeAddsUpNestedFiles(t *testing.T) {
	d := filepath.Join(t.TempDir(), "x")
	mkdir(t, filepath.Join(d, "a", "b"))
	write(t, filepath.Join(d, "a", "one"), bytes.Repeat([]byte("x"), 10))
	write(t, filepath.Join(d, "a", "b", "two"), bytes.Repeat([]byte("x"), 5))
	if n := DirSize(d); n != 15 {
		t.Fatalf("size = %d", n)
	}
}

func TestShareWorkspaceCanBeMovedToTrashRestoredAndCountsTowardCap(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "data")
	mkdir(t, data)
	ws := filepath.Join(base, "shared-bots", "b1")
	mkdir(t, filepath.Join(ws, "inbox"))
	write(t, filepath.Join(ws, "inbox", "test.txt"), bytes.Repeat([]byte("a"), 100))
	mkdir(t, filepath.Join(ws, "sub"))
	write(t, filepath.Join(ws, "sub", "doc.txt"), bytes.Repeat([]byte("b"), 200))

	moved := moveIn(t, data, "b1", ShareWorkspace, ws)
	if exists(ws) {
		t.Fatal("original workspace is no longer live")
	}
	if !exists(filepath.Join(moved, "inbox", "test.txt")) || !exists(filepath.Join(moved, "sub", "doc.txt")) {
		t.Fatal("files missing in trash")
	}
	entries := Entries(data)
	if len(entries) != 1 || entries[0].Size != 300 {
		t.Fatalf("counts share workspace bytes: %+v", entries)
	}

	if from, ok := restore(t, data, "b1", ShareWorkspace, ws); !ok || from != moved {
		t.Fatalf("restored = %q %v", from, ok)
	}
	if !exists(filepath.Join(ws, "inbox", "test.txt")) || !exists(filepath.Join(ws, "sub", "doc.txt")) {
		t.Fatal("files missing after restore")
	}
	if len(Entries(data)) != 0 {
		t.Fatal("trash must be empty after restore")
	}

	moved2 := moveIn(t, data, "b1", ShareWorkspace, ws)
	if exists(ws) || len(Entries(data)) != 1 {
		t.Fatal("second move failed")
	}
	if got := gcCap(data, 0, ^uint64(0)); got[0] != 1 {
		t.Fatalf("gc = %v", got)
	}
	if exists(moved2) || len(Entries(data)) != 0 {
		t.Fatal("expired workspace must be gone")
	}
	if _, ok := restore(t, data, "b1", ShareWorkspace, ws); ok {
		t.Fatal("nothing left to restore")
	}
}

func TestAnUnrelatedDotNumericDirIsNeitherExpiredNorCounted(t *testing.T) {
	data := t.TempDir()
	old := NowMS() - uint64((2 * time.Hour).Milliseconds())
	fresh := NowMS()
	seed(t, data, "b1", old, 10)
	seed(t, data, "b1", fresh, 1024)
	attach := filepath.Join(Root(data), fmt.Sprintf("b1.attachments.%d", old))
	mkdir(t, attach)
	write(t, filepath.Join(attach, "blob"), bytes.Repeat([]byte("x"), 10))
	stray := seed(t, data, "backups", 1, 2*1024*1024)
	stray2 := seed(t, data, "X", 1, 2*1024*1024)

	expired, evicted := GCWithCap(data, time.Hour, 4096, map[string]struct{}{"b1": {}})
	if expired != 2 || evicted != 0 {
		t.Fatalf("b1 的舊的兩份過期；別人的不算：%d %d", expired, evicted)
	}
	if !exists(filepath.Join(stray, "blob")) || !exists(filepath.Join(stray2, "blob")) {
		t.Fatal("不是我們放的，不能刪")
	}
	if !exists(filepath.Join(Root(data), fmt.Sprintf("b1.%d", fresh))) {
		t.Fatal("新的留著")
	}
}

func TestAnUnreadableSubtreeBlocksTheSizeEviction(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 讀得到任何目錄")
	}
	data := t.TempDir()
	old := NowMS() - uint64((2 * time.Hour).Milliseconds())
	seed(t, data, "b1", old, 2*1024*1024)
	fresh := seed(t, data, "b1", NowMS(), 10)
	locked := filepath.Join(fresh, "locked")
	mkdir(t, locked)
	write(t, filepath.Join(locked, "big"), bytes.Repeat([]byte("x"), 1024))
	must(t, os.Chmod(locked, 0o300))

	got := gcCap(data, 24*time.Hour, 4096)
	must(t, os.Chmod(locked, 0o700))
	if got != [2]int{0, 0} {
		t.Fatalf("量不到的那一份不算數，不因此淘汰：%v", got)
	}
	if !exists(filepath.Join(Root(data), fmt.Sprintf("b1.%d", old))) {
		t.Fatal("舊的留著")
	}
}

func TestGCOnceRunsOffTheCallerAndStopsWaitingWhenTheContextEnds(t *testing.T) {
	data := t.TempDir()
	old := NowMS() - uint64((2 * time.Hour).Milliseconds())
	for i := uint64(0); i < 200; i++ {
		p := seed(t, data, "b1", old+i, 1)
		for j := 0; j < 10; j++ {
			write(t, filepath.Join(p, fmt.Sprintf("f%d", j)), []byte("x"))
		}
	}
	ticks := make(chan struct{}, 1)
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				select {
				case ticks <- struct{}{}:
				default:
				}
			}
		}
	}()
	expired, _ := GCOnce(context.Background(), data, time.Hour, MaxBytes, KnownIn(data))
	close(stop)
	if expired != 200 {
		t.Fatalf("expired = %d", expired)
	}
	select {
	case <-ticks:
	default:
		t.Fatal("GC 跑的時候計時器一次都沒走")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if a, b := GCOnce(ctx, data, time.Hour, MaxBytes, nil); a != 0 || b != 0 {
		t.Fatalf("cancelled gc = %d %d", a, b)
	}
}

func TestKnownBotIDsSQLMatchesRustAndSkipsUnusableIDs(t *testing.T) {
	src, err := os.ReadFile("../../../crates/am-base/src/bot_trash.rs")
	must(t, err)
	if !strings.Contains(string(src), `"`+sqlKnownBotIDs+`"`) {
		t.Fatalf("bot_trash.rs 裡找不到逐字的 %q", sqlKnownBotIDs)
	}
	live, _ := testdb.Fresh(t, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
		INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, deleted_at) VALUES
		('b1','p','a','claude','h1','t',NULL), ('gone','p','b','claude','h2','t','t'), ('a.b','p','c','claude','h3','t',NULL), ('a b','p','d','claude','h4','t',NULL);`)
	path := filepath.Join(t.TempDir(), db.FileName)
	src2, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	must(t, err)
	_, err = src2.Exec("VACUUM INTO '" + path + "'")
	must(t, err)
	src2.Close()
	shadow, err := db.OpenShadowRW(path, live)
	must(t, err)
	defer shadow.Close()
	store, err := db.NewCoreStore(shadow)
	must(t, err)
	known := KnownBotIDs(context.Background(), store)
	if _, ok := known["b1"]; !ok || len(known) != 2 {
		t.Fatalf("known = %v", known)
	}
	if _, ok := known["gone"]; !ok {
		t.Fatal("已刪的 bot 也要認得")
	}
}
