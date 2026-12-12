package agycopy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type cleanupHosts struct{ home string }

func (h cleanupHosts) Fence(context.Context, string) (*ports.HostFence, error) {
	return &ports.HostFence{HostID: "local"}, nil
}
func (h cleanupHosts) Connected(context.Context, ports.HostFence) bool { return true }
func (h cleanupHosts) Home(context.Context, ports.HostFence) (string, error) {
	return h.home, nil
}
func (h cleanupHosts) RemotePath(context.Context, ports.HostFence) string { return "" }

type cleanupIdentity struct {
	info *ports.IdentityInfo
	err  error
}

type cleanupIdentities struct {
	home   string
	byName map[string]cleanupIdentity
}

func (i cleanupIdentities) ForHost(_ context.Context, _, name string) (*ports.IdentityInfo, error) {
	e, ok := i.byName[name]
	if !ok {
		return nil, nil
	}
	return e.info, e.err
}
func (i cleanupIdentities) LocalHome() string { return i.home }

type cleanupExec struct {
	mu           sync.Mutex
	scripts      []string
	removeCtxErr []error
	failRemove   bool
	failRetarget bool
	blockClone   bool
	entered      chan struct{}
	shPath       string
}

const fakeSqlite3 = `#!/bin/sh
db=""
for a in "$@"; do case "$a" in *.db) db="$a";; esac; done
sql="$*"
case "$sql" in
  *"VACUUM INTO "*)
    t=$(printf '%s' "$sql" | sed "s/.*VACUUM INTO '//; s/'$//")
    cp "$db" "$t" ;;
  *) cat >/dev/null 2>&1 || true ;;
esac
exit 0
`

func installFakeSqlite3(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sqlite3"), []byte(fakeSqlite3), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func (e *cleanupExec) PortMode() ports.Mode { return ports.ModeLive }

func (e *cleanupExec) WritePrivateFile(context.Context, ports.HostFence, string, []byte, fs.FileMode) error {
	return errors.New("unused")
}
func (e *cleanupExec) ReadFile(context.Context, ports.HostFence, string, int64) ([]byte, error) {
	return nil, errors.New("unused")
}

var (
	cloneDirRe = regexp.MustCompile(`D='([^']*)'`)
	cloneIDRe  = regexp.MustCompile(`\bN=([0-9a-f-]{36})`)
)

func (e *cleanupExec) Exec(ctx context.Context, _ ports.HostFence, cmd string, stdin []byte) (ports.ExecResult, error) {
	e.mu.Lock()
	e.scripts = append(e.scripts, cmd)
	e.mu.Unlock()
	if strings.Contains(cmd, "AGY_GONE") {
		e.mu.Lock()
		e.removeCtxErr = append(e.removeCtxErr, ctx.Err())
		fail := e.failRemove
		e.mu.Unlock()
		if fail {
			return ports.ExecResult{}, errors.New("remove script failed")
		}
	}
	if e.blockClone && strings.Contains(cmd, "VACUUM INTO") {
		if m := cloneIDRe.FindStringSubmatch(cmd); m != nil {
			if d := cloneDirRe.FindStringSubmatch(cmd); d != nil {
				dir := filepath.Join(d[1], "conversations")
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, m[1]+".db"), []byte("partial"), 0o644)
			}
		}
		if e.entered != nil {
			e.entered <- struct{}{}
		}
		<-ctx.Done()
		return ports.ExecResult{}, ctx.Err()
	}
	if e.failRetarget && strings.Contains(cmd, "-noheader") {
		return ports.ExecResult{}, errors.New("retarget query failed")
	}
	c := exec.CommandContext(ctx, "sh", "-c", cmd)
	path := "/usr/bin:/bin:" + os.Getenv("PATH")
	if e.shPath != "" {
		path = e.shPath + ":" + path
	}
	c.Env = append(os.Environ(), "PATH="+path)
	c.Stdin = bytes.NewReader(stdin)
	var out, errb bytes.Buffer
	c.Stdout = &out
	c.Stderr = &errb
	err := c.Run()
	res := ports.ExecResult{Stdout: out.String(), Stderr: errb.String()}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.ExitCode = ee.ExitCode()
			return res, nil
		}
		return res, err
	}
	return res, nil
}

func (e *cleanupExec) calls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.scripts)
}

func seedSource(t *testing.T, home, src string) (dbHash, brainHash string) {
	t.Helper()
	conv := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(conv, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(conv, src+".db")
	if err := os.WriteFile(dbPath, []byte("source-db-"+src), 0o644); err != nil {
		t.Fatal(err)
	}
	brain := filepath.Join(home, ".gemini", "antigravity-cli", "brain", src)
	if err := os.MkdirAll(brain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brain, "note.txt"), []byte("brain-"+src), 0o644); err != nil {
		t.Fatal(err)
	}
	return hashPath(t, dbPath), hashPath(t, filepath.Join(brain, "note.txt"))
}

func hashPath(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func agyDirOf(home string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

func newCleanupService(t *testing.T, home string, ex *cleanupExec, ids cleanupIdentities, seed string) *Service {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	svc, err := New(Deps{Store: store, Exec: ex, Hosts: cleanupHosts{home}, Identities: ids})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestCloneConversationCopiesAndLeavesTheSourceUntouched(t *testing.T) {
	home := t.TempDir()
	src := NewConversationID()
	dbHash, brainHash := seedSource(t, home, src)
	ex := &cleanupExec{shPath: installFakeSqlite3(t)}
	svc := newCleanupService(t, home, ex, cleanupIdentities{home: home}, "")
	next, err := svc.CloneConversation(context.Background(), "local", nil, src, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(agyDirOf(home), "conversations", next+".db")); err != nil {
		t.Fatalf("copy db missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(agyDirOf(home), "brain", next, "note.txt")); err != nil {
		t.Fatalf("copy brain missing: %v", err)
	}
	if got := hashPath(t, filepath.Join(agyDirOf(home), "conversations", src+".db")); got != dbHash {
		t.Fatalf("source db changed")
	}
	if got := hashPath(t, filepath.Join(agyDirOf(home), "brain", src, "note.txt")); got != brainHash {
		t.Fatalf("source brain changed")
	}
}

func TestCloneConversationCancelledMidCopyDiscardsThePartialCopy(t *testing.T) {
	home := t.TempDir()
	src := NewConversationID()
	dbHash, _ := seedSource(t, home, src)
	ex := &cleanupExec{blockClone: true, entered: make(chan struct{}, 1), shPath: installFakeSqlite3(t)}
	svc := newCleanupService(t, home, ex, cleanupIdentities{home: home}, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := svc.CloneConversation(ctx, "local", nil, src, nil)
		done <- err
	}()
	<-ex.entered
	cancel()
	err := <-done
	if err == nil {
		t.Fatal("cancelled clone must fail")
	}
	var orphan *OrphanCopyError
	if errors.As(err, &orphan) {
		t.Fatalf("remove should have been confirmed, got orphan %s", orphan.ID)
	}
	entries, _ := os.ReadDir(filepath.Join(agyDirOf(home), "conversations"))
	for _, en := range entries {
		if en.Name() != src+".db" {
			t.Fatalf("partial copy left behind: %s", en.Name())
		}
	}
	ex.mu.Lock()
	removeErrs := append([]error(nil), ex.removeCtxErr...)
	ex.mu.Unlock()
	if len(removeErrs) == 0 {
		t.Fatal("no compensating remove was attempted")
	}
	for _, e := range removeErrs {
		if e != nil {
			t.Fatalf("compensating remove ran with a cancelled context: %v", e)
		}
	}
	if got := hashPath(t, filepath.Join(agyDirOf(home), "conversations", src+".db")); got != dbHash {
		t.Fatalf("source db changed")
	}
}

func TestCloneConversationReportsTheOrphanIDWhenTheDiscardCannotBeConfirmed(t *testing.T) {
	home := t.TempDir()
	src := NewConversationID()
	dbHash, _ := seedSource(t, home, src)
	ex := &cleanupExec{blockClone: true, failRemove: true, entered: make(chan struct{}, 1), shPath: installFakeSqlite3(t)}
	svc := newCleanupService(t, home, ex, cleanupIdentities{home: home}, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := svc.CloneConversation(ctx, "local", nil, src, nil)
		done <- err
	}()
	<-ex.entered
	cancel()
	err := <-done
	var orphan *OrphanCopyError
	if !errors.As(err, &orphan) || orphan.ID == "" {
		t.Fatalf("want OrphanCopyError with an id, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(agyDirOf(home), "conversations", orphan.ID+".db")); statErr != nil {
		t.Fatalf("the unconfirmed partial copy should still be there for the sweep: %v", statErr)
	}
	if got := hashPath(t, filepath.Join(agyDirOf(home), "conversations", src+".db")); got != dbHash {
		t.Fatalf("source db changed")
	}
}

func TestCloneConversationRetargetFailureDiscardsTheCopy(t *testing.T) {
	home := t.TempDir()
	src := NewConversationID()
	dbHash, _ := seedSource(t, home, src)
	ex := &cleanupExec{failRetarget: true, shPath: installFakeSqlite3(t)}
	svc := newCleanupService(t, home, ex, cleanupIdentities{home: home}, "")
	cwd := "/srv/work"
	_, err := svc.CloneConversation(context.Background(), "local", nil, src, &cwd)
	if err == nil {
		t.Fatal("retarget failure must fail the clone")
	}
	var orphan *OrphanCopyError
	if errors.As(err, &orphan) {
		t.Fatalf("copy should have been discarded, got orphan %s", orphan.ID)
	}
	entries, _ := os.ReadDir(filepath.Join(agyDirOf(home), "conversations"))
	for _, en := range entries {
		if en.Name() != src+".db" {
			t.Fatalf("copy left behind after retarget failure: %s", en.Name())
		}
	}
	if got := hashPath(t, filepath.Join(agyDirOf(home), "conversations", src+".db")); got != dbHash {
		t.Fatalf("source db changed")
	}
}

func TestCloneConversationWithAnUnusableIdentityNeverRunsAScript(t *testing.T) {
	home := t.TempDir()
	src := NewConversationID()
	seedSource(t, home, src)
	cases := map[string]cleanupIdentity{
		"ghost":  {},
		"broken": {err: errors.New("cannot read identities")},
		"cc9":    {info: &ports.IdentityInfo{Name: "cc9", Kind: "claude"}},
	}
	for name, entry := range cases {
		t.Run(name, func(t *testing.T) {
			ex := &cleanupExec{}
			ids := cleanupIdentities{home: home, byName: map[string]cleanupIdentity{name: entry}}
			svc := newCleanupService(t, home, ex, ids, "")
			id := name
			if _, err := svc.CloneConversation(context.Background(), "local", &id, src, nil); err == nil {
				t.Fatal("unusable identity must fail the clone")
			}
			if ex.calls() != 0 {
				t.Fatalf("exec ran %d times despite the identity failure", ex.calls())
			}
		})
	}
}

func sweepSeed(copyID string) string {
	return fmt.Sprintf(`
INSERT INTO projects (id, path, label, created_at) VALUES ('p1','/p1','p1','2026-01-01T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','b1','agy','tok','2026-01-01T00:00:00.000Z');
INSERT INTO agy_conversation_copies (id, bot_id, host, identity, purpose, run_id, created_at) VALUES ('%s','b1','local','ghost','base',NULL,'2026-01-01T00:00:00.000Z');
UPDATE bots SET deleted_at = '2026-01-02T00:00:00.000Z' WHERE id = 'b1';`, copyID)
}

func seedCopyFiles(t *testing.T, home, id string) string {
	t.Helper()
	conv := filepath.Join(agyDirOf(home), "conversations")
	brain := filepath.Join(agyDirOf(home), "brain", id)
	if err := os.MkdirAll(conv, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(brain, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(conv, id+".db")
	if err := os.WriteFile(dbPath, []byte("copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brain, "note.txt"), []byte("brain"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dbPath
}

func queryOne[T any](t *testing.T, svc *Service, query string, args ...any) T {
	t.Helper()
	var out T
	err := svc.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return errors.New("no row")
		}
		return rows.Scan(&out)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func copyRowCount(t *testing.T, svc *Service, id string) int {
	t.Helper()
	return queryOne[int](t, svc, "SELECT COUNT(*) FROM agy_conversation_copies WHERE id = ?", id)
}

func TestSweepKeepsRegistrationsWhoseIdentityNoLongerResolves(t *testing.T) {
	home := t.TempDir()
	copyID := NewConversationID()
	dbPath := seedCopyFiles(t, home, copyID)
	ex := &cleanupExec{}
	svc := newCleanupService(t, home, ex, cleanupIdentities{home: home}, sweepSeed(copyID))
	removed, err := svc.SweepCopies(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Fatalf("removed = %d, want 0", removed)
	}
	if n := copyRowCount(t, svc, copyID); n != 1 {
		t.Fatalf("registration rows = %d, want 1 (kept)", n)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("copy file must survive a skipped sweep: %v", err)
	}
	ex.mu.Lock()
	ranRemove := false
	for _, s := range ex.scripts {
		if strings.Contains(s, "AGY_GONE") {
			ranRemove = true
		}
	}
	ex.mu.Unlock()
	if ranRemove {
		t.Fatal("remove script ran against the default home")
	}
}

func TestSweepRemovesTheCopyOnceTheIdentityResolvesAgain(t *testing.T) {
	home := t.TempDir()
	copyID := NewConversationID()
	dbPath := seedCopyFiles(t, home, copyID)
	ex := &cleanupExec{}
	ids := cleanupIdentities{home: home, byName: map[string]cleanupIdentity{
		"ghost": {info: &ports.IdentityInfo{Name: "ghost", Kind: "agy"}},
	}}
	svc := newCleanupService(t, home, ex, ids, sweepSeed(copyID))
	removed, err := svc.SweepCopies(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	if n := copyRowCount(t, svc, copyID); n != 0 {
		t.Fatalf("registration rows = %d, want 0", n)
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("copy file should be gone, stat err = %v", err)
	}
}

func TestDiscardOrRegisterBaseRegistersForTheSweepWhenTheDiscardFails(t *testing.T) {
	home := t.TempDir()
	copyID := NewConversationID()
	dbPath := seedCopyFiles(t, home, copyID)
	ex := &cleanupExec{failRemove: true}
	svc := newCleanupService(t, home, ex, cleanupIdentities{home: home}, sweepSeed(copyID))
	svc.d.Store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "DELETE FROM agy_conversation_copies WHERE id = ?", copyID)
		return err
	})
	svc.DiscardOrRegisterBase(context.Background(), "local", nil, "b1", copyID)
	if n := copyRowCount(t, svc, copyID); n != 1 {
		t.Fatalf("compensating registration rows = %d, want 1", n)
	}
	if purpose := queryOne[string](t, svc, "SELECT purpose FROM agy_conversation_copies WHERE id = ?", copyID); purpose != "base" {
		t.Fatalf("purpose = %q, want base", purpose)
	}
	ex.mu.Lock()
	ex.failRemove = false
	ex.mu.Unlock()
	removed, err := svc.SweepCopies(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("sweep removed = %d, want 1 (the compensating row must be selected)", removed)
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("copy file should be swept, stat err = %v", err)
	}
}
