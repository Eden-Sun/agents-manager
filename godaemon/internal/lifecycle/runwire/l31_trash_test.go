//go:build unix

package runwire

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/attachsweep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/bottrash"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func writeTrashFixture(t *testing.T, dir, value string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestARestrictedShareWorkspaceStaysPutWhenFoldersRootCannotBeRead(t *testing.T) {
	e := newEnv(t)
	workspace := filepath.Join(e.b.DataDir, "shared-bots", "b", "workspace")
	path := writeTrashFixture(t, workspace, "restricted workspace")
	if _, err := e.raw.Exec(`
UPDATE bots SET deleted_at='t' WHERE id='b';
UPDATE runs SET state='stopped' WHERE id='r';
INSERT INTO shared_bots (bot_id,profile,workspace,created_at) VALUES ('b','restricted',?,'t');
`, workspace); err != nil {
		t.Fatal(err)
	}
	p := stop.Purger{Store: e.b.Store, FS: e.b.RT.LocalFS, Trash: StopTrash{B: e.b}, DataDir: e.b.DataDir}
	reads := 0
	e.b.FoldersRoot = func() (*string, error) {
		reads++
		return nil, errors.New("folders root settings unreadable")
	}
	if got := p.PurgeDeletedBotDirs(e.ctx); got != 0 || reads != 1 {
		t.Fatalf("purged = %d, folders root reads = %d", got, reads)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "restricted workspace" {
		t.Fatalf("workspace file = %q, %v", got, err)
	}
	if _, found := bottrash.Latest(e.b.DataDir, "b", bottrash.ShareWorkspace); found {
		t.Fatal("workspace unexpectedly entered trash")
	}

	e.b.FoldersRoot = func() (*string, error) { return nil, nil }
	if got := p.PurgeDeletedBotDirs(e.ctx); got != 1 {
		t.Fatalf("purged after config recovered = %d, want one", got)
	}
	moved, found := bottrash.Latest(e.b.DataDir, "b", bottrash.ShareWorkspace)
	if !found {
		t.Fatal("workspace was not recorded in trash")
	}
	if got, err := os.ReadFile(filepath.Join(moved, "keep.txt")); err != nil || string(got) != "restricted workspace" {
		t.Fatalf("trashed file = %q, %v", got, err)
	}
}

func TestShadowTrashRefusesAWorkspaceOutsideItsDataDir(t *testing.T) {
	e := newEnv(t)
	workspace := filepath.Join(t.TempDir(), "b")
	path := writeTrashFixture(t, workspace, "outside workspace")
	if e.b.RT.Mode == ports.ModeLive {
		t.Fatal("fixture must be in shadow mode")
	}
	to, moved, err := (StopTrash{B: e.b}).MoveIn(e.ctx, "b", stop.TrashShareWorkspace, workspace)
	if moved || to != "" || err == nil || !strings.Contains(err.Error(), "shadow 模式不搬資料目錄以外的") {
		t.Fatalf("move = %q, %v, %v", to, moved, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "outside workspace" {
		t.Fatalf("outside file = %q, %v", got, err)
	}
	if _, found := bottrash.Latest(e.b.DataDir, "b", bottrash.ShareWorkspace); found {
		t.Fatal("outside workspace unexpectedly entered trash")
	}
}

func TestAttachmentSweepKeepsTheRemoteRowWhenHostAuthorityIsUnwired(t *testing.T) {
	e := newEnv(t)
	e.b.Auth = LateAuthority{}
	path := writeTrashFixture(t, e.b.DataDir, "cached attachment")
	if _, err := e.raw.Exec(`INSERT INTO attachments (id,bot_id,name,mime,size,local_path,agent_path,host,state,created_at)
		VALUES ('staged','b','keep.txt','text/plain',1,?,'/remote/keep.txt','remote','staging','2000-01-01T00:00:00.000Z')`, path); err != nil {
		t.Fatal(err)
	}
	if err := e.b.ReconcileAttachments(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.scalar("SELECT state FROM attachments WHERE id='staged'"); got != "failed" {
		t.Fatalf("reconcile row = %q, want failed", got)
	}
	if bytes, err := os.ReadFile(path); err != nil || string(bytes) != "cached attachment" {
		t.Fatalf("reconcile changed the cached attachment: %q, %v", bytes, err)
	}
	if n := attachsweep.SweepUnreferenced(e.ctx, e.b.AttachDeps(), 0); n != 0 {
		t.Fatalf("swept %d attachments with missing authority", n)
	}
	if got := e.scalar("SELECT state||'/'||host||agent_path FROM attachments WHERE id='staged'"); got != "failed/remote/remote/keep.txt" {
		t.Fatalf("sweep row = %q", got)
	}
	for _, entry := range e.host.Log.Snapshot() {
		if entry.Port == "host_exec" {
			t.Fatalf("unexpected host call: %+v", entry)
		}
	}
}
