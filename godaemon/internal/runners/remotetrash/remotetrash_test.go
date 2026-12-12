package remotetrash

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/remotepurge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	nowMS = int64(1791115200000)
	dayMS = int64(86_400_000)
)

type shell struct {
	mu   sync.Mutex
	ran  []string
	down atomic.Bool
}

func (s *shell) PortMode() ports.Mode { return ports.ModeReplay }

func (s *shell) Exec(ctx context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	if s.down.Load() {
		return ports.ExecResult{}, errors.New("ssh: connect to host: Connection refused")
	}
	s.mu.Lock()
	s.ran = append(s.ran, script)
	s.mu.Unlock()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-s")
	cmd.Stdin = strings.NewReader(script)
	var out, errs strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return ports.ExecResult{Stdout: out.String(), Stderr: errs.String(), ExitCode: exit.ExitCode()}, nil
	}
	return ports.ExecResult{Stdout: out.String(), Stderr: errs.String()}, err
}

func (s *shell) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return errors.New("not used")
}

func (s *shell) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("not used")
}

func (s *shell) count(match func(script string) bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, script := range s.ran {
		if match(script) {
			n++
		}
	}
	return n
}

type fakeHosts struct {
	mu    sync.Mutex
	homes map[string]string
}

func (h *fakeHosts) CurrentFence(_ context.Context, host ports.HostID) (*ports.HostFence, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.homes[host]; !ok {
		return nil, nil
	}
	return &ports.HostFence{HostID: host, Generation: 1}, nil
}

func (h *fakeHosts) Home(_ context.Context, fence ports.HostFence) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.homes[fence.HostID], nil
}

func (h *fakeHosts) IsSharedHost(context.Context, ports.HostID) bool { return false }

func (h *fakeHosts) ConnectedRemoteHosts(context.Context) []ports.HostID {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.homes))
	for host := range h.homes {
		out = append(out, host)
	}
	return out
}

type localTrash struct {
	store *db.CoreStore
}

func (localTrash) MoveIn(context.Context, ports.BotID, stop.TrashKind, string) (string, bool, error) {
	return "", false, nil
}
func (localTrash) AttachmentsDir(bot ports.BotID) string                     { return "/data/attachments/" + bot }
func (localTrash) BotDir(bot ports.BotID) (string, error)                    { return "/data/bots/" + bot, nil }
func (localTrash) HandedOffTo(context.Context, ports.BotID) (*string, error) { return nil, nil }
func (localTrash) ValidateWorkspace(context.Context, string) (string, bool)  { return "", false }
func (localTrash) GC(context.Context)                                        {}
func (localTrash) IsSharedHost(context.Context, ports.HostID) bool           { return false }
func (t localTrash) RecordRemotePurge(ctx context.Context, bot ports.BotID, host ports.HostID, ok bool, reason string) {
	remotepurge.Record(ctx, t.store, bot, host, ok, reason)
}

type box struct {
	t       *testing.T
	ctx     context.Context
	host    string
	project string
	store   *db.CoreStore
	locks   *appstate.BotLocks
	sh      *shell
	hosts   *fakeHosts
	clock   *portstest.FakeClock
	tr      *Trash
	purger  *stop.Purger
	home    string
	root    string
	trash   string
}

func remote(t *testing.T, host string) *box {
	t.Helper()
	store, _ := testdb.ShadowStore(t, "")
	home := filepath.Join(t.TempDir(), "remote-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	b := &box{
		t: t, ctx: context.Background(), host: host, project: "p", store: store,
		locks: appstate.NewBotLocks(), sh: &shell{}, hosts: &fakeHosts{homes: map[string]string{host: home}},
		clock: portstest.NewFakeClock(ports.UnixMillis(nowMS)), home: home,
	}
	b.root = filepath.Join(home, hosts.RemoteRoot)
	b.trash = filepath.Join(b.root, "bots-trash")
	b.tr = New(Deps{Store: store, Locks: b.locks, Hosts: b.hosts, Exec: b.sh, Clock: b.clock})
	b.purger = &stop.Purger{Store: store, Trash: localTrash{store: store}, Remote: b.hosts, Exec: b.sh, Clock: b.clock}
	b.sql("INSERT INTO projects (id,path,label,host,created_at) VALUES ('p','/p','p',?,?)", host, db.Now())
	return b
}

func (b *box) registerHost(host string) string {
	b.t.Helper()
	home := filepath.Join(b.t.TempDir(), "remote-home-"+host)
	if err := os.MkdirAll(home, 0o700); err != nil {
		b.t.Fatal(err)
	}
	b.hosts.mu.Lock()
	b.hosts.homes[host] = home
	b.hosts.mu.Unlock()
	return filepath.Join(home, hosts.RemoteRoot)
}

func (b *box) sql(stmt string, args ...any) {
	b.t.Helper()
	if err := b.store.Write(b.ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(b.ctx, stmt, args...)
		return err
	}); err != nil {
		b.t.Fatalf("%s: %v", stmt, err)
	}
}

func (b *box) column(stmt string, args ...any) []*string {
	b.t.Helper()
	var out []*string
	if err := b.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(b.ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v *string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	}); err != nil {
		b.t.Fatalf("%s: %v", stmt, err)
	}
	return out
}

func (b *box) count(stmt string, args ...any) string {
	b.t.Helper()
	got := b.column(stmt, args...)
	if len(got) != 1 || got[0] == nil {
		b.t.Fatalf("%s: %v", stmt, got)
	}
	return *got[0]
}

func (b *box) bot(name string) string {
	b.t.Helper()
	id := db.NewULID()
	b.sql("INSERT INTO bots (id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,created_at) VALUES (?,?,?,'claude','[]',0,1,'tok',?)", id, b.project, name, db.Now())
	return id
}

func (b *box) delete(id string) {
	b.t.Helper()
	b.sql("UPDATE bots SET deleted_at = ? WHERE id = ?", db.Now(), id)
}

func (b *box) undelete(id string) {
	b.t.Helper()
	b.sql("UPDATE bots SET deleted_at = NULL WHERE id = ?", id)
}

func (b *box) dir(id string) string { return filepath.Join(b.root, "bots", id) }

func (b *box) backup(id string, ms int64) string {
	return filepath.Join(b.trash, fmt.Sprintf("%s.%d", id, ms))
}

func (b *box) fence() ports.HostFence { return ports.HostFence{HostID: b.host, Generation: 1} }

func (b *box) purge(id string) bool { return b.purger.PurgeBotDir(b.ctx, id, b.host) }

func (b *box) gcHost() { b.tr.GCHost(b.ctx, b.host) }

func (b *box) restoreBot(id string) {
	b.t.Helper()
	guard, err := b.locks.LockBot(b.ctx, id)
	if err != nil {
		b.t.Fatal(err)
	}
	defer guard.Unlock()
	b.undelete(id)
	b.tr.RestoreFor(b.ctx, id)
}

func (b *box) gcEverything(keep time.Duration, maxBytes uint64) (int, int) {
	b.t.Helper()
	var known []string
	for _, name := range entries(b.trash) {
		if id, _, ok := strings.Cut(name, "."); ok {
			known = append(known, id)
		}
	}
	return b.gc(keep, maxBytes, known)
}

func (b *box) gc(keep time.Duration, maxBytes uint64, known []string) (int, int) {
	b.t.Helper()
	expired, evicted, err := b.tr.GC(b.ctx, b.fence(), keep, maxBytes, known)
	if err != nil {
		b.t.Fatal(err)
	}
	return expired, evicted
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func write(t *testing.T, path, content string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func entries(dir string) []string {
	list, _ := os.ReadDir(dir)
	out := make([]string, 0, len(list))
	for _, e := range list {
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	mkdir(t, filepath.Dir(link))
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func unprivileged(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
}

func seed(t *testing.T, trash, id string, ms int64, kb int) string {
	t.Helper()
	d := filepath.Join(trash, fmt.Sprintf("%s.%d", id, ms))
	write(t, filepath.Join(d, "blob"), strings.Repeat("x", kb*1024))
	return d
}

func isSymlink(t *testing.T, path string) bool {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode()&os.ModeSymlink != 0
}

func TestADeletedRemoteBotDirGoesToTheTrashAndComesBackOnRestore(t *testing.T) {
	b := remote(t, "trashbox-roundtrip")
	id := b.bot("alfa")
	dir := b.dir(id)
	write(t, dir+"/spool/ev.json", "pending")

	if !b.purge(id) {
		t.Fatal("purge failed")
	}
	if exists(dir) {
		t.Fatal("still there")
	}
	trashed := entries(b.trash)
	if len(trashed) != 1 || !strings.HasPrefix(trashed[0], id+".") {
		t.Fatal(trashed)
	}
	if got := b.column("SELECT purged_at FROM remote_bot_dir_purges WHERE bot_id = ?", id); len(got) != 1 || got[0] == nil {
		t.Fatal("not recorded as purged", got)
	}

	b.delete(id)
	b.restoreBot(id)
	if read(t, dir+"/spool/ev.json") != "pending" {
		t.Fatal("spool not restored")
	}
	if got := entries(b.trash); len(got) != 0 {
		t.Fatal(got)
	}
	if got := b.column("SELECT bot_id FROM remote_bot_dir_purges WHERE bot_id = ?", id); len(got) != 0 {
		t.Fatal("mark kept after restore", got)
	}

	b.clock.Advance(time.Second)
	if !b.purge(id) {
		t.Fatal("second purge failed")
	}
	mkdir(t, dir)
	b.tr.RestoreFor(b.ctx, id)
	if got := entries(b.trash); len(got) != 1 {
		t.Fatal("an existing directory was overwritten", got)
	}
	if exists(dir + "/spool") {
		t.Fatal("restored over a rebuilt directory")
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if !b.purge(id) {
		t.Fatal("nothing to move is still a success")
	}
	if got := entries(b.trash); len(got) != 1 {
		t.Fatal(got)
	}
}

func TestRestoreTakesTheNewestCopy(t *testing.T) {
	b := remote(t, "trashbox-newest")
	id := b.bot("alfa")
	for ms, tag := range map[int64]string{900: "oldest", 1000: "old", 2000: "new"} {
		write(t, b.backup(id, ms)+"/tag", tag)
	}
	b.tr.RestoreFor(b.ctx, id)
	if got := read(t, b.dir(id)+"/tag"); got != "new" {
		t.Fatal(got)
	}
}

func TestARemoteSymlinkIsNotARebuiltBotDir(t *testing.T) {
	b := remote(t, "trashbox-symlink")
	id := b.bot("alfa")
	dir := b.dir(id)
	write(t, b.backup(id, 1000)+"/keep.txt", "secret")
	outside := filepath.Join(b.root, "outside")
	write(t, outside+"/victim.txt", "keep-me")
	symlink(t, outside, dir)

	b.tr.RestoreFor(b.ctx, id)
	if read(t, dir+"/keep.txt") != "secret" || read(t, outside+"/victim.txt") != "keep-me" {
		t.Fatal("restore went through the link")
	}
	if exists(outside+"/keep.txt") || isSymlink(t, dir) {
		t.Fatal("the backup landed inside the link target")
	}

	if err := os.Rename(dir, b.backup(id, 2000)); err != nil {
		t.Fatal(err)
	}
	write(t, dir+"/fresh.txt", "new")
	b.tr.RestoreFor(b.ctx, id)
	if read(t, dir+"/fresh.txt") != "new" || !exists(b.backup(id, 2000)+"/keep.txt") {
		t.Fatal("a real directory was replaced")
	}
}

func TestExpiredTrashEntriesAreRemovedAndFreshOnesKept(t *testing.T) {
	b := remote(t, "trashbox-gc")
	old, fresh := nowMS-8*dayMS, nowMS-dayMS
	for _, name := range []string{fmt.Sprintf("aaa.%d", old), fmt.Sprintf("bbb.%d", fresh), "notes.txt.bak", "ccc"} {
		mkdir(t, filepath.Join(b.trash, name))
	}
	if expired, evicted := b.gcEverything(KeepDays*24*time.Hour, MaxBytes); expired != 1 || evicted != 0 {
		t.Fatal(expired, evicted)
	}
	want := []string{fmt.Sprintf("bbb.%d", fresh), "ccc", "notes.txt.bak"}
	if got := entries(b.trash); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	b.gcHost()
	if got := entries(b.trash); len(got) != 3 {
		t.Fatal(got)
	}
}

func TestTheOldestRemoteEntriesGoFirstOnceTheTrashIsOverItsSizeCap(t *testing.T) {
	b := remote(t, "trashbox-cap")
	oldest, mid, newest := seed(t, b.trash, "b1", nowMS-3000, 64), seed(t, b.trash, "b2", nowMS-2000, 64), seed(t, b.trash, "b3", nowMS-1000, 64)

	if expired, evicted := b.gcEverything(time.Hour, 100*1024*1024); expired != 0 || evicted != 0 {
		t.Fatal(expired, evicted)
	}
	if !exists(oldest) || !exists(mid) || !exists(newest) {
		t.Fatal("under the cap nothing goes")
	}
	if expired, evicted := b.gcEverything(time.Hour, 100*1024); expired != 0 || evicted != 2 {
		t.Fatal(expired, evicted)
	}
	if exists(oldest) || exists(mid) || !exists(newest) {
		t.Fatal(entries(b.trash))
	}
}

func TestRemoteExpiryRunsBeforeTheSizeCap(t *testing.T) {
	b := remote(t, "trashbox-both")
	seed(t, b.trash, "b1", nowMS-10_000, 64)
	mid, newest := seed(t, b.trash, "b2", nowMS-2000, 64), seed(t, b.trash, "b3", nowMS-1000, 64)

	if expired, evicted := b.gcEverything(5*time.Second, 100*1024); expired != 1 || evicted != 1 {
		t.Fatal(expired, evicted)
	}
	if exists(mid) || !slices.Equal(entries(b.trash), []string{filepath.Base(newest)}) {
		t.Fatal(entries(b.trash))
	}
}

func TestRemoteEntriesWithUnparseableNamesAreNeverTouched(t *testing.T) {
	b := remote(t, "trashbox-alien")
	mkdir(t, b.trash+"/not-a-trash-entry")
	write(t, b.trash+"/README", "x")

	if expired, evicted := b.gcEverything(0, 0); expired != 0 || evicted != 0 {
		t.Fatal(expired, evicted)
	}
	if got := entries(b.trash); !slices.Equal(got, []string{"README", "not-a-trash-entry"}) {
		t.Fatal(got)
	}
}

func TestRemoteGCDoesNotFollowASymlinkedTrashRootOutsideTheInstance(t *testing.T) {
	b := remote(t, "trashbox-root-link")
	outside := filepath.Join(b.root, "outside")
	write(t, outside+"/b1.1/keep.txt", "outside data")
	symlink(t, outside, b.trash)

	if expired, evicted := b.gc(0, 0, []string{"b1"}); expired != 0 || evicted != 0 {
		t.Fatal(expired, evicted)
	}
	if !exists(outside + "/b1.1/keep.txt") {
		t.Fatal("remote GC must never traverse the trash-root symlink")
	}
}

func TestRemoteGCDoesNotFollowASymlinkedParentOutsideTheInstance(t *testing.T) {
	b := remote(t, "trashbox-parent-link")
	outside := filepath.Join(t.TempDir(), "outside-config")
	victim := outside + "/agents-manager/bots-trash/b1.1"
	write(t, victim+"/keep.txt", "outside data")
	symlink(t, outside, filepath.Join(b.home, ".config"))

	if expired, evicted := b.gc(0, 0, []string{"b1"}); expired != 0 || evicted != 0 {
		t.Fatal(expired, evicted)
	}
	if !exists(victim + "/keep.txt") {
		t.Fatal("remote GC must never traverse a parent symlink")
	}
}

func TestRemoteRestoreDoesNotTakeAnEntryThroughASymlinkedTrashRoot(t *testing.T) {
	b := remote(t, "trashbox-restore-root-link")
	outside := filepath.Join(b.root, "outside")
	external := outside + "/b1.9999999999999"
	write(t, external+"/keep.txt", "outside data")
	symlink(t, outside, b.trash)

	if _, restored, err := b.tr.Restore(b.ctx, b.fence(), "b1", b.dir("b1")); err != nil || restored {
		t.Fatal(restored, err)
	}
	if !exists(external+"/keep.txt") || exists(b.dir("b1")) {
		t.Fatal("restore must not move an entry reached through the trash-root symlink")
	}
}

func TestRemoteRestoreDoesNotFollowASymlinkedParentOutsideTheInstance(t *testing.T) {
	b := remote(t, "trashbox-parent-link-restore")
	outside := filepath.Join(t.TempDir(), "outside-config")
	external := outside + "/agents-manager/bots-trash/b1.9999999999999"
	write(t, external+"/keep.txt", "outside data")
	symlink(t, outside, filepath.Join(b.home, ".config"))

	if _, restored, err := b.tr.Restore(b.ctx, b.fence(), "b1", b.dir("b1")); err != nil || restored {
		t.Fatal(restored, err)
	}
	if !exists(external+"/keep.txt") || exists(outside+"/agents-manager/bots/b1") {
		t.Fatal("restore must not move an entry through a parent symlink")
	}
}

func TestARemoteEntryWhoseNameHasSpacesIsNeverEvictedForSize(t *testing.T) {
	b := remote(t, "trashbox-space")
	spaced := filepath.Join(b.trash, fmt.Sprintf("has space.%d", nowMS-9000))
	write(t, spaced+"/blob", strings.Repeat("x", 64*1024))
	ours := seed(t, b.trash, "b1", nowMS-1000, 64)

	if expired, evicted := b.gcEverything(time.Hour, 0); expired != 0 || evicted != 0 {
		t.Fatal(expired, evicted)
	}
	if !exists(spaced) || !exists(ours) {
		t.Fatal(entries(b.trash))
	}
}

func TestAHostThatNeverReconnectsStillHasItsExpiredTrashCleaned(t *testing.T) {
	b := remote(t, "trashbox-poll")
	id := b.bot("alfa")
	mkdir(t, b.dir(id))
	old, fresh := nowMS-(KeepDays+1)*dayMS, nowMS-dayMS
	mkdir(t, b.backup(id, old))
	mkdir(t, b.backup(id, fresh))
	sweeper := remotepurge.New(remotepurge.Deps{Store: b.store, Locks: b.locks, Hosts: b.hosts, Trash: b.tr, Purger: b.purger, Clock: b.clock})

	if purged, kept := sweeper.Sweep(b.ctx, b.host); purged != 0 || kept != 0 {
		t.Fatal(purged, kept)
	}
	if got := entries(b.trash); !slices.Equal(got, []string{filepath.Base(b.backup(id, fresh))}) {
		t.Fatal(got)
	}
}

func TestAFailedMoveStaysOwed(t *testing.T) {
	b := remote(t, "trashbox-down")
	id := b.bot("alfa")
	mkdir(t, b.dir(id))
	b.sh.down.Store(true)
	if b.purge(id) || !exists(b.dir(id)) {
		t.Fatal("a failed move reported success")
	}
	if got := b.count("SELECT COUNT(*) FROM remote_bot_dir_purges WHERE bot_id = ? AND purged_at IS NULL AND attempts = 1", id); got != "1" {
		t.Fatal(got)
	}
}

func TestRestoreWithoutABackupKeepsAValidSymlink(t *testing.T) {
	b := remote(t, "trashbox-link-nobackup")
	id := b.bot("alfa")
	dir := b.dir(id)
	outside := filepath.Join(b.root, "outside")
	write(t, outside+"/victim.txt", "keep-me")
	symlink(t, outside, dir)
	mkdir(t, b.trash)

	b.tr.RestoreFor(b.ctx, id)
	if !isSymlink(t, dir) || read(t, dir+"/victim.txt") != "keep-me" {
		t.Fatal("an empty trash lost the link")
	}

	write(t, b.backup(id, 1000), "not a dir")
	b.tr.RestoreFor(b.ctx, id)
	if !isSymlink(t, dir) || read(t, dir+"/victim.txt") != "keep-me" {
		t.Fatal("a non-directory entry lost the link")
	}
}

func TestAFailedRestoreMovePutsTheSymlinkBack(t *testing.T) {
	unprivileged(t)
	b := remote(t, "trashbox-link-mvfail")
	id := b.bot("alfa")
	dir := b.dir(id)
	outside := filepath.Join(b.root, "outside")
	write(t, outside+"/victim.txt", "keep-me")
	symlink(t, outside, dir)
	backup := b.backup(id, 1000)
	write(t, backup+"/keep.txt", "secret")
	chmod(t, b.trash, 0o500)

	_, restored, err := b.tr.Restore(b.ctx, b.fence(), id, dir)
	chmod(t, b.trash, 0o700)
	if err == nil || restored {
		t.Fatal("a move that cannot happen is a failure, not a missing backup", restored)
	}
	if !isSymlink(t, dir) || read(t, dir+"/victim.txt") != "keep-me" || !exists(backup+"/keep.txt") {
		t.Fatal("the link or the backup was lost")
	}
}

func restoreIgnoresTypedAndOddSuffixes(t *testing.T, host string, plainMS, oddMS int64) {
	t.Helper()
	b := remote(t, host)
	id := b.bot("alfa")
	write(t, b.backup(id, plainMS)+"/tag", "plain")
	for _, kind := range []string{"attachments", "share_workspace", "old-copy"} {
		write(t, filepath.Join(b.trash, fmt.Sprintf("%s.%s.%d", id, kind, oddMS), "tag"), kind)
	}

	b.tr.RestoreFor(b.ctx, id)
	if got := read(t, b.dir(id)+"/tag"); got != "plain" {
		t.Fatal(got)
	}
	if got := entries(b.trash); len(got) != 3 {
		t.Fatal(got)
	}
}

func TestATypedSuffixWithANewerNumberIsNotRestoredAsTheBotDir(t *testing.T) {
	restoreIgnoresTypedAndOddSuffixes(t, "trashbox-suffix-newer", 1000, 9000)
}

func TestThePlainCopyWinsEvenWhenTypedSuffixesAreOlder(t *testing.T) {
	restoreIgnoresTypedAndOddSuffixes(t, "trashbox-suffix-older", 9000, 1000)
}

func TestAForeignDotNumericDirOnTheRemoteTrashIsLeftAlone(t *testing.T) {
	b := remote(t, "trashbox-foreign")
	id := b.bot("alfa")
	for _, name := range []string{fmt.Sprintf("%s.%d", id, nowMS-8*dayMS), "backups.1", "X.1"} {
		write(t, filepath.Join(b.trash, name, "keep.txt"), "x")
	}
	if expired, evicted := b.gc(KeepDays*24*time.Hour, MaxBytes, []string{id}); expired != 1 || evicted != 0 {
		t.Fatal(expired, evicted)
	}
	if got := entries(b.trash); !slices.Equal(got, []string{"X.1", "backups.1"}) {
		t.Fatal(got)
	}
}

func TestASymlinkedTrashRootNeverReceivesABotDir(t *testing.T) {
	b := remote(t, "trashbox-symlink-root")
	id := b.bot("alfa")
	write(t, b.dir(id)+"/keep.txt", "mine")
	outside := mkdir(t, filepath.Join(b.root, "outside-trash"))
	symlink(t, outside, b.trash)

	if b.purge(id) {
		t.Fatal("a symlinked trash root accepted a bot dir")
	}
	if read(t, b.dir(id)+"/keep.txt") != "mine" || len(entries(outside)) != 0 {
		t.Fatal(entries(outside))
	}
}

func TestAnUnmeasurableEntryBlocksTheSizeEviction(t *testing.T) {
	unprivileged(t)
	b := remote(t, "trashbox-du-unknown")
	id := b.bot("alfa")
	write(t, b.backup(id, nowMS-3_600_000)+"/big", strings.Repeat("x", 2*1024*1024))
	locked := b.backup(id, nowMS) + "/locked"
	write(t, locked+"/f", "x")
	chmod(t, locked, 0o300)

	expired, evicted, err := b.tr.GC(b.ctx, b.fence(), 7*24*time.Hour, 1024, []string{id})
	chmod(t, locked, 0o700)
	if err != nil || expired != 0 || evicted != 0 {
		t.Fatal(expired, evicted, err)
	}
	if got := entries(b.trash); len(got) != 2 {
		t.Fatal(got)
	}
}

func TestAMeasuredSizeEvictionStillRemovesTheOldestAndKeepsTheNewest(t *testing.T) {
	b := remote(t, "trashbox-du-measured")
	id := b.bot("alfa")
	for _, ms := range []int64{nowMS - 3_600_000, nowMS} {
		write(t, b.backup(id, ms)+"/big", strings.Repeat("x", 2*1024*1024))
	}
	if expired, evicted := b.gc(7*24*time.Hour, 1024, []string{id}); expired != 0 || evicted != 1 {
		t.Fatal(expired, evicted)
	}
	if got := entries(b.trash); !slices.Equal(got, []string{filepath.Base(b.backup(id, nowMS))}) {
		t.Fatal(got)
	}
}

func TestARestoreWhileTheHostIsOfflineCompletesOnReconnectBeforeGC(t *testing.T) {
	b := remote(t, "trashbox-offline-restore")
	id := b.bot("alfa")
	dir := b.dir(id)
	write(t, dir+"/spool/ev.json", "pending")
	if !b.purge(id) {
		t.Fatal("purge failed")
	}
	if err := os.Rename(filepath.Join(b.trash, entries(b.trash)[0]), b.backup(id, nowMS-8*dayMS)); err != nil {
		t.Fatal(err)
	}

	b.delete(id)
	b.sh.down.Store(true)
	b.restoreBot(id)
	if exists(dir) || len(entries(b.trash)) != 1 {
		t.Fatal("offline: nothing restored, the backup stays")
	}

	b.sh.down.Store(false)
	b.gcHost()
	if read(t, dir+"/spool/ev.json") != "pending" {
		t.Fatal("not restored on reconnect")
	}
	if got := entries(b.trash); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAHandedOffProjectIsNeverRestoredFromTheRemoteTrash(t *testing.T) {
	b := remote(t, "trashbox-handoff")
	id := b.bot("alfa")
	backup := b.backup(id, nowMS)
	write(t, backup+"/keep.txt", "mine")
	b.sql("UPDATE projects SET handed_off_to = 'mac' WHERE id = ?", b.project)

	b.gcHost()
	if exists(b.dir(id)) || read(t, backup+"/keep.txt") != "mine" {
		t.Fatal("a handed-off project was restored")
	}

	b.sql("UPDATE projects SET handed_off_to = NULL WHERE id = ?", b.project)
	b.gcHost()
	if read(t, b.dir(id)+"/keep.txt") != "mine" || len(entries(b.trash)) != 0 {
		t.Fatal(entries(b.trash))
	}
}

func TestABotDeletedAfterTheListWasReadIsNotRestored(t *testing.T) {
	b := remote(t, "trashbox-deleted-late")
	alive, late := b.bot("alfa"), b.bot("bravo")
	for _, id := range []string{alive, late} {
		write(t, b.backup(id, nowMS)+"/keep.txt", "mine")
	}
	remotepurge.Record(b.ctx, b.store, late, b.host, true, "")
	b.tr.afterList = func(string) { b.delete(late) }

	b.gcHost()
	if read(t, b.dir(alive)+"/keep.txt") != "mine" {
		t.Fatal("the live bot was not restored")
	}
	if exists(b.dir(late)) || !exists(b.backup(late, nowMS)) {
		t.Fatal("a bot deleted after the list was restored")
	}
	if got := b.count("SELECT COUNT(*) FROM remote_bot_dir_purges WHERE bot_id = ?", late); got != "1" {
		t.Fatal("the purge mark was forgotten", got)
	}
}

func TestAProjectHandedOffAfterTheRestoreListIsNotRestored(t *testing.T) {
	b := remote(t, "trashbox-handoff-late")
	id := b.bot("alfa")
	backup := b.backup(id, nowMS)
	write(t, backup+"/keep.txt", "mine")
	b.tr.afterList = func(string) { b.sql("UPDATE projects SET handed_off_to='mac' WHERE id=?", b.project) }

	b.gcHost()
	if exists(b.dir(id)) || read(t, backup+"/keep.txt") != "mine" {
		t.Fatal("restored for the daemon that took the project over")
	}
}

func TestABotWhoseLockIsBusyIsSkippedThisRound(t *testing.T) {
	b := remote(t, "trashbox-lock-busy")
	id := b.bot("alfa")
	backup := b.backup(id, nowMS)
	write(t, backup+"/keep.txt", "mine")
	remotepurge.Record(b.ctx, b.store, id, b.host, true, "")

	held, err := b.locks.LockBot(b.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	b.gcHost()
	if exists(b.dir(id)) || !exists(backup) {
		t.Fatal("restored while the lock was held")
	}
	if got := b.count("SELECT COUNT(*) FROM remote_bot_dir_purges WHERE bot_id = ?", id); got != "1" {
		t.Fatal("the mark of a skipped bot was forgotten", got)
	}
	held.Unlock()

	b.gcHost()
	if read(t, b.dir(id)+"/keep.txt") != "mine" {
		t.Fatal("not restored on the next round")
	}
}

func TestABusyBotsExpiredBackupIsNotCleanedBeforeItIsRestored(t *testing.T) {
	b := remote(t, "trashbox-lock-busy-old")
	id := b.bot("alfa")
	backup := b.backup(id, nowMS-8*dayMS)
	write(t, backup+"/keep.txt", "mine")
	remotepurge.Record(b.ctx, b.store, id, b.host, true, "")

	held, err := b.locks.LockBot(b.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	b.gcHost()
	if exists(b.dir(id)) || !exists(backup) {
		t.Fatal("an expired backup of a busy bot was cleaned")
	}
	held.Unlock()

	b.gcHost()
	if read(t, b.dir(id)+"/keep.txt") != "mine" {
		t.Fatal("not restored after the lock was released")
	}
}

func isListing(script string) bool {
	return strings.Contains(script, "AM_IDS_END") && strings.Contains(script, "for e in")
}

func isRestore(script string) bool { return strings.Contains(script, "best=\n") }

func TestASweepWithAnEmptyTrashRunsOneListingAndNoPerBotRestore(t *testing.T) {
	b := remote(t, "trashbox-idle")
	for _, name := range []string{"alfa", "bravo", "charlie", "delta", "echo"} {
		b.bot(name)
	}
	b.gcHost()
	if got := b.sh.count(isRestore); got != 0 {
		t.Fatal("an empty trash still ran per-bot restores", got)
	}
	if got := b.sh.count(isListing); got != 1 {
		t.Fatal(got)
	}
}

func TestAFailingRestoreDoesNotStopExpiryOfOtherBots(t *testing.T) {
	unprivileged(t)
	b := remote(t, "trashbox-fail-one")
	stuck, gone := b.bot("alfa"), b.bot("bravo")
	b.delete(gone)
	fresh, old := mkdir(t, b.backup(stuck, nowMS)), mkdir(t, b.backup(gone, nowMS-8*dayMS))
	bots := mkdir(t, filepath.Join(b.root, "bots"))
	chmod(t, bots, 0o500)

	b.gcHost()
	chmod(t, bots, 0o700)
	if !exists(fresh) {
		t.Fatal("the backup of the failed restore was cleaned")
	}
	if exists(old) {
		t.Fatal("one failed restore stopped the expiry of the others")
	}
}

func TestAFailedRestoresExpiredBackupIsNotCleaned(t *testing.T) {
	unprivileged(t)
	b := remote(t, "trashbox-fail-old")
	stuck := b.bot("alfa")
	old := mkdir(t, b.backup(stuck, nowMS-8*dayMS))
	bots := mkdir(t, filepath.Join(b.root, "bots"))
	chmod(t, bots, 0o500)
	t.Cleanup(func() { _ = os.Chmod(bots, 0o700) })

	b.gcHost()
	if !exists(old) {
		t.Fatal("the expired backup of a restore that failed was cleaned")
	}
	b.gcHost()
	if !exists(old) {
		t.Fatal("the expired backup of a restore that is backing off was cleaned")
	}
}

func TestARestoreWithoutABackupOnAnotherHostKeepsTheOldHostsPurgeMark(t *testing.T) {
	b := remote(t, "trashbox-mark-a")
	b.registerHost("trashbox-mark-b")
	id := b.bot("alfa")
	b.delete(id)
	b.sql("UPDATE projects SET host = 'trashbox-mark-b' WHERE id = ?", b.project)

	b.tr.RestoreFor(b.ctx, id)

	if got := b.count("SELECT COUNT(*) FROM remote_bot_dir_purges WHERE bot_id = ? AND host = 'trashbox-mark-a' AND purged_at IS NULL", id); got != "1" {
		t.Fatal("the old host's mark was cleared", got)
	}
	if got := b.count("SELECT COUNT(*) FROM remote_bot_dir_purges WHERE bot_id = ?", id); got != "1" {
		t.Fatal(got)
	}
	var owed []string
	if err := b.store.Read(func(q db.CoreConn) (err error) {
		owed, err = remotepurge.Pending(b.ctx, q, "trashbox-mark-a", false)
		return err
	}); err != nil || !slices.Contains(owed, id) {
		t.Fatal(owed, err)
	}
}

func TestARestoreThatReallyHappensOnTheOwningHostClearsItsMark(t *testing.T) {
	b := remote(t, "trashbox-mark-ok")
	id := b.bot("alfa")
	write(t, b.backup(id, 1000)+"/keep.txt", "x")
	b.delete(id)

	b.tr.RestoreFor(b.ctx, id)

	if !exists(b.dir(id) + "/keep.txt") {
		t.Fatal("the backup did not come back")
	}
	if got := b.column("SELECT bot_id FROM remote_bot_dir_purges WHERE bot_id = ?", id); len(got) != 0 {
		t.Fatal("the mark stayed after a real restore", got)
	}
}

func TestASweepOnOneHostKeepsAnotherHostsPurgeMark(t *testing.T) {
	b := remote(t, "trashbox-mark-sweep")
	id := b.bot("alfa")
	b.sql("INSERT INTO remote_bot_dir_purges (bot_id, host, purged_at, updated_at) VALUES (?, 'trashbox-mark-other', ?, ?)", id, db.Now(), db.Now())

	b.gcHost()

	got := b.column("SELECT host FROM remote_bot_dir_purges WHERE bot_id = ?", id)
	if len(got) != 1 || *got[0] != "trashbox-mark-other" {
		t.Fatal("another host's mark was forgotten", got)
	}
}

func TestASweepForgetsOnlyTheMarksOfLiveBotsWithoutABackup(t *testing.T) {
	b := remote(t, "trashbox-mark-own")
	plain, gone := b.bot("alfa"), b.bot("bravo")
	for _, id := range []string{plain, gone} {
		remotepurge.Record(b.ctx, b.store, id, b.host, true, "")
	}
	b.delete(gone)

	b.gcHost()

	left := b.column("SELECT bot_id FROM remote_bot_dir_purges")
	if len(left) != 1 || *left[0] != gone {
		t.Fatal("only the live bot without a backup loses its mark", len(left))
	}
}

func TestARestoreThatKeepsFailingBacksOffInsteadOfRetryingEveryRound(t *testing.T) {
	unprivileged(t)
	b := remote(t, "trashbox-backoff")
	stuck := b.bot("backoff-stuck")
	fresh := mkdir(t, b.backup(stuck, nowMS))
	bots := mkdir(t, filepath.Join(b.root, "bots"))
	chmod(t, bots, 0o500)
	t.Cleanup(func() { _ = os.Chmod(bots, 0o700) })
	calls := func() int {
		return b.sh.count(func(script string) bool { return strings.Contains(script, "B='"+stuck+"'") })
	}

	b.gcHost()
	if calls() != 1 || !exists(fresh) {
		t.Fatal("the first round tries once and keeps the backup", calls())
	}
	if got := b.count("SELECT attempts FROM remote_restore_backoff WHERE host = ? AND bot_id = ?", b.host, stuck); got != "1" {
		t.Fatal(got)
	}

	b.gcHost()
	if calls() != 1 || !exists(fresh) {
		t.Fatal("the second round is still backing off", calls())
	}

	b.sql("UPDATE remote_restore_backoff SET next_attempt_at = ? WHERE host = ? AND bot_id = ?", "2000-01-01T00:00:00.000Z", b.host, stuck)
	chmod(t, bots, 0o700)
	b.gcHost()
	if calls() != 2 || exists(fresh) {
		t.Fatal("not retried once the backoff was due", calls())
	}
	if got := b.count("SELECT COUNT(*) FROM remote_restore_backoff WHERE bot_id = ?", stuck); got != "0" {
		t.Fatal("the backoff mark stayed after a successful restore", got)
	}
}

func TestARestoreThatGaveUpStopsRetryingKeepsTheBackupAndAlertsOnce(t *testing.T) {
	unprivileged(t)
	b := remote(t, "trashbox-gave-up")
	stuck := b.bot("gave-up")
	fresh := mkdir(t, b.backup(stuck, nowMS))
	bots := mkdir(t, filepath.Join(b.root, "bots"))
	chmod(t, bots, 0o500)
	t.Cleanup(func() { _ = os.Chmod(bots, 0o700) })
	calls := func() int {
		return b.sh.count(func(script string) bool { return strings.Contains(script, "B='"+stuck+"'") })
	}
	b.sql("INSERT INTO remote_restore_backoff (host, bot_id, attempts, last_error, next_attempt_at, updated_at) VALUES (?, ?, ?, 'boom', '2000-01-01T00:00:00.000Z', ?)",
		b.host, stuck, remotepurge.RestoreGiveUpAfter-1, db.Now())
	alerts := func() string {
		return b.count("SELECT COUNT(*) FROM supervisor_inbox WHERE kind = 'ops_alert' AND event_key = ?", "ops_alert:daemon:remote_restore_gave_up:"+b.host+":"+stuck)
	}

	b.gcHost()
	if calls() != 1 || !exists(fresh) {
		t.Fatal("the last allowed attempt still runs", calls())
	}
	if alerts() != "1" {
		t.Fatal("no ops_alert when giving up", alerts())
	}
	payload := b.count("SELECT payload_json FROM supervisor_inbox WHERE kind = 'ops_alert' AND bot_id = ?", stuck)
	for _, want := range []string{`"reason":"remote_restore_gave_up"`, `"subject":"` + stuck + `"`, "補還原連續失敗 12 次", gaveUpAction} {
		if !strings.Contains(payload, want) {
			t.Fatalf("payload misses %s: %s", want, payload)
		}
	}

	b.sql("UPDATE remote_restore_backoff SET next_attempt_at = '2000-01-01T00:00:00.000Z' WHERE bot_id = ?", stuck)
	b.gcHost()
	b.gcHost()
	if calls() != 1 || !exists(fresh) {
		t.Fatal("retried after giving up", calls())
	}
	if alerts() != "1" {
		t.Fatal("alerted more than once", alerts())
	}
}

func TestAHalfRemovedRemoteBackupIsNeverRestored(t *testing.T) {
	unprivileged(t)
	b := remote(t, "trashbox-half-removed")
	id := b.bot("alfa")
	backup := b.backup(id, nowMS-8*dayMS)
	write(t, backup+"/spool/ev.json", "pending")
	write(t, backup+"/stuck/f", "x")
	chmod(t, backup+"/stuck", 0o500)

	b.gc(KeepDays*24*time.Hour, MaxBytes, []string{id})
	left := entries(b.trash)
	t.Cleanup(func() {
		for _, n := range left {
			_ = os.Chmod(filepath.Join(b.trash, n, "stuck"), 0o700)
		}
	})
	if exists(backup) || len(left) == 0 {
		t.Fatal("a half-removed copy stayed under its own name", left)
	}
	for _, n := range left {
		if !strings.HasSuffix(n, ".deleting") {
			t.Fatal(left)
		}
	}

	b.tr.RestoreFor(b.ctx, id)
	if exists(b.dir(id)) {
		t.Fatal("restore moved a .deleting copy back")
	}

	for _, n := range left {
		chmod(t, filepath.Join(b.trash, n, "stuck"), 0o700)
	}
	b.gc(KeepDays*24*time.Hour, MaxBytes, []string{id})
	if got := entries(b.trash); len(got) != 0 {
		t.Fatal("the leftover .deleting was not collected", got)
	}
}

func TestABackupWhoseRestoreHoldsTheBotLockIsNotCleaned(t *testing.T) {
	b := remote(t, "trashbox-restore-locked")
	id := b.bot("alfa")
	b.delete(id)
	backup := b.backup(id, nowMS-8*dayMS)
	write(t, backup+"/keep.txt", "mine")

	held, err := b.locks.LockBot(b.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	b.gcHost()
	if !exists(backup) {
		t.Fatal("cleaned while a restore held the lock")
	}
	b.undelete(id)
	b.tr.RestoreFor(b.ctx, id)
	held.Unlock()
	if read(t, b.dir(id)+"/keep.txt") != "mine" {
		t.Fatal("the restore lost its backup")
	}
}

func TestABotRestoredAfterTheListKeepsItsBackupThisRound(t *testing.T) {
	b := remote(t, "trashbox-restored-late")
	id := b.bot("alfa")
	b.delete(id)
	backup := b.backup(id, nowMS-8*dayMS)
	write(t, backup+"/keep.txt", "mine")
	b.tr.afterList = func(string) { b.undelete(id) }

	b.gcHost()
	if !exists(backup) {
		t.Fatal("a bot that came back after the list lost its backup")
	}
	b.tr.afterList = nil
	b.gcHost()
	if read(t, b.dir(id)+"/keep.txt") != "mine" {
		t.Fatal("not restored on the next round")
	}
}

func TestADeletedBotsExpiredBackupIsStillCleaned(t *testing.T) {
	b := remote(t, "trashbox-deleted-old")
	id := b.bot("alfa")
	b.delete(id)
	mkdir(t, b.backup(id, nowMS-8*dayMS))
	b.gcHost()
	if got := entries(b.trash); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestALocalOrUnknownHostIsNeverTouched(t *testing.T) {
	b := remote(t, "trashbox-known")
	id := b.bot("alfa")
	mkdir(t, b.backup(id, nowMS-8*dayMS))
	b.hosts.homes[LocalHost] = b.home
	b.tr.GCHost(b.ctx, LocalHost)
	b.tr.GCHost(b.ctx, "nobody")
	b.sql("UPDATE projects SET host = 'local' WHERE id = ?", b.project)
	b.tr.RestoreFor(b.ctx, id)
	b.sql("UPDATE projects SET host = 'nobody' WHERE id = ?", b.project)
	b.tr.RestoreFor(b.ctx, id)
	if got := b.sh.count(func(string) bool { return true }); got != 0 {
		t.Fatal("a local or unknown host reached the shell", got)
	}
}

func TestAnUnreachableHostKeepsEveryBackupAndWritesNothing(t *testing.T) {
	b := remote(t, "trashbox-unreachable")
	live, gone := b.bot("alfa"), b.bot("bravo")
	b.delete(gone)
	remotepurge.Record(b.ctx, b.store, live, b.host, true, "")
	mkdir(t, b.backup(live, nowMS-8*dayMS))
	mkdir(t, b.backup(gone, nowMS-8*dayMS))
	b.sh.down.Store(true)

	b.gcHost()

	if got := entries(b.trash); len(got) != 2 {
		t.Fatal(got)
	}
	if got := b.count("SELECT COUNT(*) FROM remote_bot_dir_purges WHERE bot_id = ?", live); got != "1" {
		t.Fatal("a listing that failed still forgot marks", got)
	}
	if got := b.count("SELECT COUNT(*) FROM remote_restore_backoff"); got != "0" {
		t.Fatal(got)
	}
}

func TestAnInvalidBotIDNeverReachesTheShell(t *testing.T) {
	b := remote(t, "trashbox-ids")
	for _, id := range []string{"", "..", "a b", "x;rm", "b1/.."} {
		if _, err := b.tr.botDir(b.ctx, b.fence(), id); err == nil {
			t.Fatal(id)
		}
	}
	b.hosts.homes[b.host] = ""
	if _, _, err := b.tr.Restore(b.ctx, b.fence(), "b1", "/x"); err == nil {
		t.Fatal("an empty remote home was accepted")
	}
	if _, err := b.tr.BackedUpIDs(b.ctx, b.fence()); err == nil {
		t.Fatal("an empty remote home was accepted")
	}
	if _, _, err := b.tr.GC(b.ctx, b.fence(), 0, 0, nil); err == nil {
		t.Fatal("an empty remote home was accepted")
	}
	if got := b.sh.count(func(string) bool { return true }); got != 0 {
		t.Fatal(got)
	}
}

func TestParseGC(t *testing.T) {
	for out, want := range map[string][4]int{
		"AM_TRASH_GC 1 2 3\n":                  {1, 2, 3, 1},
		"noise\r\nAM_TRASH_GC 4 5\r\n":         {4, 5, 0, 1},
		"AM_TRASH_GC 4 5 x\n":                  {4, 5, 0, 1},
		"AM_TRASH_GC 4\n":                      {0, 0, 0, 0},
		"AM_TRASH_GC a 1 0\n":                  {0, 0, 0, 0},
		"AM_TRASH_GC 1 -1 0\n":                 {0, 0, 0, 0},
		"AM_TRASH_GC x 1\nAM_TRASH_GC 1 1 1\n": {0, 0, 0, 0},
		"":                                     {0, 0, 0, 0},
	} {
		expired, evicted, unknown, ok := parseGC(out)
		got := [4]int{expired, evicted, unknown, 0}
		if ok {
			got[3] = 1
		}
		if got != want {
			t.Errorf("%q: %v", out, got)
		}
	}
}

func TestAnUnconfirmedScriptIsAnError(t *testing.T) {
	b := remote(t, "trashbox-unconfirmed")
	silent := &scripted{out: "something else\n"}
	tr := New(Deps{Store: b.store, Locks: b.locks, Hosts: b.hosts, Exec: silent, Clock: b.clock})
	if _, _, err := tr.Restore(b.ctx, b.fence(), "b1", "/x"); err == nil || !strings.Contains(err.Error(), "did not confirm") {
		t.Fatal(err)
	}
	if _, err := tr.BackedUpIDs(b.ctx, b.fence()); err == nil || !strings.Contains(err.Error(), "did not confirm") {
		t.Fatal(err)
	}
	if _, _, err := tr.GC(b.ctx, b.fence(), 0, 0, nil); err == nil || !strings.Contains(err.Error(), "did not confirm") {
		t.Fatal(err)
	}
	silent.out = "AM_ID a\nAM_ID  b \nAM_IDS_END trailing\n"
	if _, err := tr.BackedUpIDs(b.ctx, b.fence()); err == nil {
		t.Fatal("the end marker must be a whole line")
	}
	silent.out = "AM_ID a\nAM_ID  b \nAM_IDS_END\n"
	if ids, err := tr.BackedUpIDs(b.ctx, b.fence()); err != nil || !slices.Equal(ids, []string{"a", "b"}) {
		t.Fatal(ids, err)
	}
	silent.out = "AM_RESTORED /t/b1.5 \n"
	if from, restored, err := tr.Restore(b.ctx, b.fence(), "b1", "/x"); err != nil || !restored || from != "/t/b1.5" {
		t.Fatal(from, restored, err)
	}
	silent.out, silent.exit = "AM_RESTORED /t/b1.5\n", 1
	if _, restored, err := tr.Restore(b.ctx, b.fence(), "b1", "/x"); err == nil || restored {
		t.Fatal("a failed script is never a restore")
	}
}

func TestLinesEndOnlyAtALineFeedLikeRust(t *testing.T) {
	for out, want := range map[string][]string{
		"":             nil,
		"\n":           {""},
		"a":            {"a"},
		"a\n":          {"a"},
		"a\r\n":        {"a"},
		"a\r":          {"a\r"},
		"a\r\r\n":      {"a\r"},
		"a\rb\n":       {"a\rb"},
		"a\n\nb":       {"a", "", "b"},
		"a\r\nb\r":     {"a", "b\r"},
		"a\n\r":        {"a", "\r"},
		"a\r\n\r\n":    {"a", ""},
		"AM_IDS_END\r": {"AM_IDS_END\r"},
	} {
		if got := lines(out); !slices.Equal(got, want) {
			t.Errorf("%q: %q", out, got)
		}
	}
}

type listingAs struct {
	*shell
	out string
}

func (l *listingAs) Exec(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (ports.ExecResult, error) {
	if isListing(script) {
		return ports.ExecResult{Stdout: l.out}, nil
	}
	return l.shell.Exec(ctx, fence, script, stdin)
}

func isGC(script string) bool { return strings.Contains(script, "AM_TRASH_GC") }

func TestAListingWhoseEndMarkerEndsInALoneCarriageReturnStopsTheRound(t *testing.T) {
	for _, c := range []struct {
		name, out string
		confirmed bool
	}{
		{"bare", "AM_IDS_END", true},
		{"lf", "AM_IDS_END\n", true},
		{"crlf", "AM_IDS_END\r\n", true},
		{"lone-cr", "AM_IDS_END\r", false},
		{"lone-cr-after-ids", "AM_ID a\r\nAM_IDS_END\r", false},
		{"cr-cr-lf", "AM_IDS_END\r\r\n", false},
		{"cr-inside", "AM_IDS_END\rAM_ID a\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := remote(t, "trashbox-end-"+c.name)
			answer := &listingAs{shell: b.sh, out: c.out}
			tr := New(Deps{Store: b.store, Locks: b.locks, Hosts: b.hosts, Exec: answer, Clock: b.clock})
			live := b.bot("alfa")
			remotepurge.Record(b.ctx, b.store, live, b.host, true, "")

			ids, err := tr.BackedUpIDs(b.ctx, b.fence())
			if c.confirmed != (err == nil) {
				t.Error("listing", ids, err)
			}
			if err != nil && !strings.Contains(err.Error(), "did not confirm") {
				t.Error(err)
			}

			tr.GCHost(b.ctx, b.host)

			marks := b.column("SELECT bot_id FROM remote_bot_dir_purges")
			gcs := b.sh.count(isGC)
			if c.confirmed {
				if len(marks) != 0 || gcs != 1 {
					t.Fatal("a confirmed empty listing forgets the mark and goes on to clean", len(marks), gcs)
				}
				return
			}
			if len(marks) != 1 || *marks[0] != live {
				t.Fatal("an unconfirmed listing must leave the purge mark alone", len(marks))
			}
			if gcs != 0 || b.sh.count(isRestore) != 0 {
				t.Fatal("an unconfirmed listing must stop the round before any restore or clean", gcs)
			}
		})
	}
}

type scripted struct {
	shell
	out      string
	exit     int
	deadline []time.Duration
}

func (s *scripted) Exec(ctx context.Context, _ ports.HostFence, _ string, _ []byte) (ports.ExecResult, error) {
	if at, ok := ctx.Deadline(); ok {
		s.deadline = append(s.deadline, time.Until(at).Round(time.Second))
	}
	return ports.ExecResult{Stdout: s.out, ExitCode: s.exit}, nil
}

func TestRestoreWaitsTenSecondsAndTheRestThirty(t *testing.T) {
	b := remote(t, "trashbox-timeouts")
	s := &scripted{out: "AM_NONE\nAM_IDS_END\nAM_TRASH_GC 0 0 0\n"}
	tr := New(Deps{Store: b.store, Locks: b.locks, Hosts: b.hosts, Exec: s, Clock: b.clock})
	_, _, _ = tr.Restore(b.ctx, b.fence(), "b1", "/x")
	_, _ = tr.BackedUpIDs(b.ctx, b.fence())
	_, _, _ = tr.GC(b.ctx, b.fence(), 0, 0, nil)
	if !slices.Equal(s.deadline, []time.Duration{10 * time.Second, 30 * time.Second, 30 * time.Second}) {
		t.Fatal(s.deadline)
	}
}

func TestTheInstanceRootIsUsed(t *testing.T) {
	b := remote(t, "trashbox-instance")
	tr := New(Deps{Store: b.store, Locks: b.locks, Hosts: b.hosts, Exec: b.sh, Clock: b.clock, Instance: "dev"})
	id := b.bot("alfa")
	root := filepath.Join(b.home, hosts.RemoteRoot, "instances", "dev")
	write(t, filepath.Join(root, "bots-trash", id+".1000", "keep.txt"), "mine")
	write(t, b.backup(id, 2000)+"/keep.txt", "other instance")

	tr.RestoreFor(b.ctx, id)
	if read(t, filepath.Join(root, "bots", id, "keep.txt")) != "mine" || exists(b.dir(id)) || !exists(b.backup(id, 2000)) {
		t.Fatal("the restore left its instance")
	}
}

func rustLiteral(t *testing.T, src, marker string) string {
	t.Helper()
	at := strings.Index(src, marker)
	if at < 0 {
		t.Fatalf("marker drifted: %s", marker)
	}
	rest := src[at+len(marker):]
	rest = rest[strings.IndexByte(rest, '"')+1:]
	var b strings.Builder
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if c == '"' {
			return b.String()
		}
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		switch rest[i] {
		case 'n':
			b.WriteByte('\n')
		case '"', '\\':
			b.WriteByte(rest[i])
		case '\n':
			for i+1 < len(rest) && strings.IndexByte(" \t\n", rest[i+1]) >= 0 {
				i++
			}
		default:
			t.Fatalf("unknown escape \\%c", rest[i])
		}
	}
	t.Fatal("unterminated literal")
	return ""
}

func TestScriptsAreVerbatim(t *testing.T) {
	src := read(t, "../../../../crates/am-base/src/remote_trash.rs")
	guard := regexp.MustCompile(`(?s)format!\(\s*r#"(.*?)"#`).FindStringSubmatch(src)
	if guard == nil || guard[1] != guardTmpl {
		t.Error("guard.sh.tmpl drifted from trash_root_guard")
	}
	for name, c := range map[string][2]string{
		"restore.sh.tmpl": {restoreTmpl, `let guard = trash_root_guard(&home, "printf 'AM_NONE\\n'", false);
    let script = format!(`},
		"ids.sh.tmpl": {idsTmpl, `let guard = trash_root_guard(&home, "printf 'AM_IDS_END\\n'", false);
    let script = format!(`},
		"gc.sh.tmpl": {gcTmpl, `let known_sh = sh_quote(&known.join(" "));
    let script = format!(`},
	} {
		if rustLiteral(t, src, c[1]) != c[0] {
			t.Errorf("%s drifted from remote_trash.rs", name)
		}
	}
	if got := rustLiteral(t, src, `let mk = if create { `); got != guardMkdir {
		t.Errorf("guardMkdir drifted: %q", got)
	}
	for _, fallback := range []string{restoreFallback, idsFallback, gcFallback} {
		if !strings.Contains(src, `trash_root_guard(&home, "`+strings.ReplaceAll(fallback, `\`, `\\`)+`", false)`) {
			t.Errorf("fallback drifted: %s", fallback)
		}
	}
	for _, lit := range []string{
		`const RESTORE_TIMEOUT: Duration = Duration::from_secs(10);`,
		`format!("{home}/{remote_root}/bots-trash")`,
		`d = sh_quote(dir),
        t = sh_quote(&trash_dir),
        guard = guard,
        id = sh_quote(bot_id),`,
		`let out = conn.ssh_exec_timeout(&script, RESTORE_TIMEOUT).await?;
    if let Some(from) = out.lines().find_map(|l| l.strip_prefix("AM_RESTORED ")) {
        Ok(Some(from.trim().to_string()))
    } else if out.contains("AM_KEPT") || out.contains("AM_NONE") {
        Ok(None)
    } else {
        bail!("remote restore from bots-trash did not confirm: {}", out.trim())`,
		`if !out.lines().any(|l| l == "AM_IDS_END") {
        bail!("remote bots-trash listing did not confirm: {}", out.trim())
    }
    Ok(out.lines().filter_map(|l| l.strip_prefix("AM_ID ")).map(|id| id.trim().to_string()).collect())`,
		`let cutoff = now_ms().saturating_sub(keep.as_millis());
    let max_kb = max_bytes / 1024;`,
		`.find_map(|l| l.strip_prefix("AM_TRASH_GC "))`,
		`Some((it.next()?.parse::<usize>().ok()?, it.next()?.parse::<usize>().ok()?, it.next().and_then(|u| u.parse::<usize>().ok()).unwrap_or(0)))`,
		`.ok_or_else(|| anyhow::anyhow!("remote bots-trash gc did not confirm: {}", out.trim()))?;`,
	} {
		if !strings.Contains(src, lit) {
			t.Errorf("remote_trash.rs drifted: %s", lit)
		}
	}
}

func TestRunnerSQLAndConstantsAreVerbatim(t *testing.T) {
	runner := read(t, "../../../../daemon/src/runners/remote_trash.rs")
	if !strings.Contains(runner, `"`+sqlLiveBotsOnHost+`"`) {
		t.Error("sqlLiveBotsOnHost drifted")
	}
	if got := rustLiteral(t, runner, `let mut sql = `); got != sqlForgetMarksWithoutBackup {
		t.Errorf("sqlForgetMarksWithoutBackup drifted: %s", got)
	}
	if got := rustLiteral(t, runner, `let key = format!(`); got != "ops_alert:daemon:remote_restore_gave_up:{host}:{id}" || fmt.Sprintf(gaveUpKey, "{host}", "{id}") != got {
		t.Errorf("gaveUpKey drifted: %s", got)
	}
	detail := strings.NewReplacer("{host}", "%s", "{id}", "%s", "{attempts}", "%d").Replace(rustLiteral(t, runner, `serde_json::json!({}),
        format!(`))
	if detail != gaveUpDetail {
		t.Errorf("gaveUpDetail drifted: %s", detail)
	}
	for _, lit := range []string{
		`"` + gaveUpReason + `",
        id,
        serde_json::json!({}),`,
		`"` + gaveUpAction + `",`,
		`push_ops_alert(&app.db, &key, Some(id), &payload)`,
		`sql.push_str(&format!(" AND bot_id NOT IN ({})", vec!["?"; backed.len()].join(", ")));`,
		`let mut q = sqlx::query(&sql).bind(host).bind(host);`,
		`Ok(Some((attempts, due))) if !due || attempts >= crate::remote_purge::RESTORE_GIVE_UP_AFTER => {`,
		`if attempts == crate::remote_purge::RESTORE_GIVE_UP_AFTER {
                    give_up_alert(app, host, id, attempts).await;`,
		`Ok(Some(b)) if b.deleted_at.is_some() || u.live.contains(id) => {`,
		`for id in u.backed.iter().filter(|id| !u.failed.contains(*id) && !u.busy.contains(*id)) {`,
		`let Some(conn) = app.hosts.get(host).await else { return };
    if conn.is_local() {
        return;
    }
    let Some(unrestored) = restore_pending(app, host, &conn).await else {`,
		`Duration::from_secs(crate::bot_trash::KEEP_DAYS * 86_400),
        crate::bot_trash::MAX_BYTES,
        &known,`,
		`Ok(h) if h != crate::config::LOCAL_HOST => h,
        Ok(_) => return,`,
		`Ok(None) => crate::remote_purge::forget(app, bot_id, &host).await,`,
		`forget_marks_without_backup(app, host, &backed).await;
    Some(out)`,
	} {
		if !strings.Contains(runner, lit) {
			t.Errorf("runners/remote_trash.rs drifted: %s", lit)
		}
	}
	botTrash := read(t, "../../../../crates/am-base/src/bot_trash.rs")
	for _, lit := range []string{
		fmt.Sprintf("pub const KEEP_DAYS: u64 = %d;", KeepDays),
		"pub const MAX_BYTES: u64 = 2 * 1024 * 1024 * 1024;",
	} {
		if !strings.Contains(botTrash, lit) {
			t.Errorf("bot_trash.rs drifted: %s", lit)
		}
	}
	if MaxBytes != 2<<30 || ExecTimeout != 30*time.Second || RestoreTimeout != 10*time.Second {
		t.Error("constants drifted")
	}
	if !strings.Contains(read(t, "../../../../crates/am-base/src/hosts.rs"), "const SSH_EXEC_TIMEOUT: Duration = Duration::from_secs(30);") {
		t.Error("SSH_EXEC_TIMEOUT drifted")
	}
}

func TestRemoteEffectsOnlyGoThroughThePorts(t *testing.T) {
	src := read(t, "remotetrash.go")
	for _, banned := range []string{`"os"`, `"os/exec"`, `"net`, `"database/sql"`, "time.Now(", "time.Sleep("} {
		if strings.Contains(src, banned) {
			t.Errorf("remotetrash.go reaches outside its ports: %s", banned)
		}
	}
}
