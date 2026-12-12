//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

type failingInbox struct {
	admin.LocalShare
	before func(folder string)
}

func (f failingInbox) EnsureInbox(folder string) error {
	if f.before != nil {
		f.before(folder)
	}
	return errors.New("inbox refused")
}

func shareRollbackCore(t *testing.T, mode ports.Mode) (*core, shareCreation, string) {
	t.Helper()
	c := shadowCore(t, nil)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "folders")
	c.rt.Mode = mode
	c.share.admin.Home = filepath.Join(base, "home")
	c.share.sources.settings = func() (shareSettings, bool) { return shareSettings{foldersRoot: &root}, true }
	mustShareDir(t, c.share.admin.Home)
	wireExec(t, c, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1',?,'p','local','t')", base)
	wireExec(t, c, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','b1','claude','tok','t')")
	return c, shareCreation{c}, root
}

func mustShareDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
}

func shareFolderWithFile(t *testing.T, dir string) string {
	t.Helper()
	mustShareDir(t, dir)
	file := filepath.Join(dir, "user.txt")
	if err := os.WriteFile(file, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func shareKept(t *testing.T, file, why string) {
	t.Helper()
	if got, err := os.ReadFile(file); err != nil || string(got) != "keep me" {
		t.Fatalf("%s: %q %v", why, got, err)
	}
}

func shareGone(t *testing.T, path, why string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: %v", why, err)
	}
}

func shareRows(t *testing.T, c *core) int {
	t.Helper()
	var n int
	if err := c.conn.QueryRowContext(wireCtx, "SELECT count(*) FROM shared_bots").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func newShareFolder(name string) apicore.ShareFolder {
	return apicore.ShareFolder{Kind: "new", Name: name}
}

func TestAShareReservationThatFailsRemovesOnlyTheFolderItJustMade(t *testing.T) {
	stages := map[string]func(*testing.T, *core){
		"the inbox cannot be made": func(_ *testing.T, c *core) {
			c.share.admin.Local = failingInbox{LocalShare: c.share.admin.Local}
		},
		"the row cannot be written": func(t *testing.T, c *core) {
			if err := c.share.store.InsertShareBot(wireCtx, "b1", "restricted", "/somewhere/else"); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, breakStage := range stages {
		t.Run(name, func(t *testing.T) {
			c, s, root := shareRollbackCore(t, ports.ModeLive)
			neighbour := shareFolderWithFile(t, filepath.Join(root, "neighbour"))
			existing := shareFolderWithFile(t, filepath.Join(filepath.Dir(root), "project", "site"))
			breakStage(t, c)
			rows := shareRows(t, c)

			if _, err := s.ReserveShareBot(wireCtx, "local", "b1", "restricted", newShareFolder("support"), false); err == nil {
				t.Fatal("the reservation must fail")
			}
			shareGone(t, filepath.Join(root, "support"), "the folder made for the failed reservation must go")

			if _, err := s.ReserveShareBot(wireCtx, "local", "b1", "restricted", newShareFolder("neighbour"), true); err == nil {
				t.Fatal("the replayed reservation must fail")
			}
			shareKept(t, neighbour, "a replay reuses a folder it did not make, so a failure must leave it")

			if _, err := s.ReserveShareBot(wireCtx, "local", "b1", "restricted", apicore.ShareFolder{Kind: "existing", Path: filepath.Dir(existing)}, false); err == nil {
				t.Fatal("the reservation over an existing folder must fail")
			}
			shareKept(t, existing, "an existing folder belongs to the user")
			if got := shareRows(t, c); got != rows {
				t.Fatalf("a failed reservation must not leave a row: %d, had %d", got, rows)
			}
		})
	}
}

func TestAShareBotThatWasNeverCreatedTakesBackOnlyItsOwnFolder(t *testing.T) {
	c, s, root := shareRollbackCore(t, ports.ModeLive)
	neighbour := shareFolderWithFile(t, filepath.Join(root, "neighbour"))
	ws, err := s.ReserveShareBot(wireCtx, "local", "b1", "restricted", newShareFolder("support"), false)
	if err != nil || !ws.CreatedFolder || ws.Workspace != filepath.Join(root, "support") {
		t.Fatalf("%+v %v", ws, err)
	}
	shareFolderWithFile(t, filepath.Join(ws.Workspace, "inbox"))
	s.FinishShareBot(wireCtx, "local", "b1", ws, false)
	shareGone(t, ws.Workspace, "the folder made for a bot that was never created must go, contents included")
	if n := shareRows(t, c); n != 0 {
		t.Fatalf("the reservation row must go too, %d left", n)
	}
	shareKept(t, neighbour, "the other share folders stay")

	again := shareFolderWithFile(t, ws.Workspace)
	s.FinishShareBot(wireCtx, "local", "b1", ws, false)
	shareKept(t, again, "a second rollback must not touch what now sits at that path")

	existing := shareFolderWithFile(t, filepath.Join(filepath.Dir(root), "project", "site"))
	ws, err = s.ReserveShareBot(wireCtx, "local", "b1", "trusted", apicore.ShareFolder{Kind: "existing", Path: filepath.Dir(existing)}, false)
	if err != nil || ws.CreatedFolder {
		t.Fatalf("%+v %v", ws, err)
	}
	s.FinishShareBot(wireCtx, "local", "b1", ws, false)
	shareKept(t, existing, "an existing folder is never taken back")
	if n := shareRows(t, c); n != 0 {
		t.Fatalf("the reservation over an existing folder must still lose its row, %d left", n)
	}
}

func TestAFinishedShareBotKeepsItsFolderForGood(t *testing.T) {
	c, s, _ := shareRollbackCore(t, ports.ModeLive)
	ws, err := s.ReserveShareBot(wireCtx, "local", "b1", "restricted", newShareFolder("support"), false)
	if err != nil {
		t.Fatal(err)
	}
	file := shareFolderWithFile(t, ws.Workspace)
	s.FinishShareBot(wireCtx, "local", "b1", ws, true)
	shareKept(t, file, "a created bot keeps its folder")
	var cwd string
	if err := c.conn.QueryRowContext(wireCtx, "SELECT cwd FROM bots WHERE id = 'b1'").Scan(&cwd); err != nil || cwd != ws.Workspace {
		t.Fatalf("the bot must work inside its folder: %q %v", cwd, err)
	}
	s.FinishShareBot(wireCtx, "local", "b1", ws, false)
	shareKept(t, file, "once finished, a late rollback must not remove the folder")
	if err := c.share.admin.RemoveAll(ws.Workspace); !errors.Is(err, errShareFolderNotOurs) {
		t.Fatalf("a finished folder is no longer ours to remove: %v", err)
	}
	shareKept(t, file, "a refused removal leaves the folder")
}

func TestAShareRollbackRefusesEveryPathButTheFolderItMade(t *testing.T) {
	c, _, root := shareRollbackCore(t, ports.ModeLive)
	base := filepath.Dir(root)
	inRoot := shareFolderWithFile(t, filepath.Join(root, "plain"))
	deep := shareFolderWithFile(t, filepath.Join(root, "plain", "sub"))
	outside := shareFolderWithFile(t, filepath.Join(base, "project", "site"))

	if err := c.share.admin.RemoveAll(filepath.Dir(inRoot)); !errors.Is(err, errShareFolderNotOurs) {
		t.Fatalf("a folder nobody recorded must be refused: %v", err)
	}
	for why, dir := range map[string]string{
		"the root itself":          root,
		"deeper than one level":    filepath.Dir(deep),
		"outside the root":         filepath.Dir(outside),
		"an uncleaned spelling":    filepath.Join(root, "plain") + "/sub/..",
		"the parent of the root":   base,
		"a trailing slash":         filepath.Join(root, "plain") + "/",
		"the filesystem root":      "/",
		"a climb out of the root":  root + "/../project/site",
		"a double slash in the id": root + "//plain",
	} {
		if err := c.share.made.add(dir); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
		if err := c.removeMadeShareFolder(dir); err == nil {
			t.Errorf("%s (%s) must be refused even when it was recorded", why, dir)
		}
		for _, file := range []string{inRoot, deep, outside} {
			shareKept(t, file, why)
		}
	}
}

func TestAShareRollbackNeverFollowsOrRemovesWhatReplacedTheFolder(t *testing.T) {
	swaps := map[string]func(t *testing.T, dir, outside string){
		"a symlink to another folder": func(t *testing.T, dir, outside string) {
			if err := os.Symlink(outside, dir); err != nil {
				t.Fatal(err)
			}
		},
		"another folder with the same name": func(t *testing.T, dir, _ string) { mustShareDir(t, dir) },
		"a plain file": func(t *testing.T, dir, _ string) {
			if err := os.WriteFile(dir, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, swap := range swaps {
		t.Run(name, func(t *testing.T) {
			c, s, root := shareRollbackCore(t, ports.ModeLive)
			outside := shareFolderWithFile(t, filepath.Join(filepath.Dir(root), "project", "site"))
			aside := filepath.Join(filepath.Dir(root), "aside")
			c.share.admin.Local = failingInbox{LocalShare: c.share.admin.Local, before: func(dir string) {
				shareFolderWithFile(t, dir)
				if err := os.Rename(dir, aside); err != nil {
					t.Fatal(err)
				}
				swap(t, dir, filepath.Dir(outside))
			}}
			if _, err := s.ReserveShareBot(wireCtx, "local", "b1", "restricted", newShareFolder("support"), false); err == nil {
				t.Fatal("the reservation must fail")
			}
			if _, err := os.Lstat(filepath.Join(root, "support")); err != nil {
				t.Fatalf("what replaced the folder is not ours to remove: %v", err)
			}
			shareKept(t, outside, "the rollback must not reach through the replacement")
			shareKept(t, filepath.Join(aside, "user.txt"), "the moved folder is left alone")
		})
	}
}

func TestAShareFolderThatIsASymlinkIsNeverRecorded(t *testing.T) {
	c, _, root := shareRollbackCore(t, ports.ModeLive)
	outside := shareFolderWithFile(t, filepath.Join(filepath.Dir(root), "project", "site"))
	mustShareDir(t, root)
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Dir(outside), link); err != nil {
		t.Fatal(err)
	}
	if c.shareFolderMade(link); len(c.share.made.byDir) != 0 {
		t.Fatalf("a symlink must not be recorded as a folder this daemon made: %v", c.share.made.byDir)
	}
	if err := c.share.admin.RemoveAll(link); !errors.Is(err, errShareFolderNotOurs) {
		t.Fatalf("a symlink must be refused: %v", err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatal(err)
	}
	shareKept(t, outside, "the target of the symlink stays")
}

func TestAShareRollbackWorksThroughASymlinkedRootAndStopsWithoutSettings(t *testing.T) {
	c, s, root := shareRollbackCore(t, ports.ModeLive)
	physical := filepath.Join(filepath.Dir(root), "physical")
	mustShareDir(t, physical)
	if err := os.Symlink(physical, root); err != nil {
		t.Fatal(err)
	}
	ws, err := s.ReserveShareBot(wireCtx, "local", "b1", "restricted", newShareFolder("support"), false)
	if err != nil || ws.Workspace != filepath.Join(physical, "support") {
		t.Fatalf("%+v %v", ws, err)
	}
	s.FinishShareBot(wireCtx, "local", "b1", ws, false)
	shareGone(t, ws.Workspace, "a symlinked root must not stop the rollback")

	if ws, err = s.ReserveShareBot(wireCtx, "local", "b1", "restricted", newShareFolder("support"), false); err != nil {
		t.Fatal(err)
	}
	file := shareFolderWithFile(t, ws.Workspace)
	c.share.sources.settings = nil
	if err := c.share.admin.RemoveAll(ws.Workspace); !errors.Is(err, errShareSeam) {
		t.Fatalf("without the folders root nothing may be removed: %v", err)
	}
	shareKept(t, file, "a removal without settings leaves the folder")
}

func TestShareCreationOutsideLiveModeNeitherMakesNorRemovesAnything(t *testing.T) {
	c, s, root := shareRollbackCore(t, ports.ModeReplay)
	if _, err := s.ReserveShareBot(wireCtx, "local", "b1", "restricted", newShareFolder("support"), false); !isNotWired(err, "share bot folder") {
		t.Fatalf("a shadow core must refuse to make share folders: %v", err)
	}
	shareGone(t, root, "not even the folders root may be made")
	if n := shareRows(t, c); n != 0 {
		t.Fatalf("no row may be written, got %d", n)
	}

	file := shareFolderWithFile(t, filepath.Join(root, "support"))
	if err := c.share.store.InsertShareBot(wireCtx, "b1", "restricted", filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	c.shareFolderMade(filepath.Dir(file))
	for _, created := range []bool{true, false} {
		s.FinishShareBot(wireCtx, "local", "b1", apicore.ShareWorkspace{Workspace: filepath.Dir(file), CreatedFolder: true}, created)
	}
	s.KeepNewRemoteShare(wireCtx, "b1")
	shareKept(t, file, "a shadow core must not remove the folder")
	if n := shareRows(t, c); n != 1 {
		t.Fatalf("a shadow core must not roll back the row, %d left", n)
	}
	var cwd *string
	if err := c.conn.QueryRowContext(wireCtx, "SELECT cwd FROM bots WHERE id = 'b1'").Scan(&cwd); err != nil || cwd != nil {
		t.Fatalf("a shadow core must not move the bot: %v %v", cwd, err)
	}
	if err := c.share.admin.RemoveAll(filepath.Dir(file)); err == nil {
		t.Fatal("a removal outside the shadow root must be refused")
	}
	if _, ok := c.share.made.take(filepath.Dir(file)); ok {
		t.Fatal("a shadow core must not record folders to remove")
	}
	shareKept(t, file, "a refused removal leaves the folder")
}
