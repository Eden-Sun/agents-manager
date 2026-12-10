package admin

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

func messageOf(err error) string {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return ""
	}
	m, _ := lc.Body["message"].(string)
	return m
}

func TestAQuickOpWhoseSSHFailsGivesItsHostSlotBack(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "quick-fail", MinClaude, false)
	site, ok := RemoteSiteAt(f.conn, f.name, f.home, "", false, "b1", filepath.Join(f.home, "ws"))
	if !ok {
		t.Fatal("site")
	}
	f.tr.mu.Lock()
	f.tr.override = func(string) ([]byte, error, bool) { return nil, errors.New("ssh down"), true }
	f.tr.mu.Unlock()
	for i := 0; i < HostShareSlots+1; i++ {
		if _, err := site.InboxHas(bg, []string{"a"}); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if n := len(HostSlot(f.name)); n != 0 {
		t.Fatalf("ssh failure leaked %d host slots", n)
	}
}

func TestOutboxStreamGivesTheDownloadSlotBackWhenTheHostSlotIsFull(t *testing.T) {
	r := makeTestRemoteSite(t, "host-stream-busy-1")
	mustWrite(t, filepath.Join(r.site.Outbox, "a.txt"), []byte("x"))
	held := []*Permit{}
	for i := 0; i < HostShareSlots; i++ {
		p, ok := HostSlot(r.site.Host).TryAcquire()
		if !ok {
			t.Fatal(i)
		}
		held = append(held, p)
	}
	defer func() {
		for _, p := range held {
			p.Release()
		}
	}()
	if _, err := r.site.OutboxStream(bg, "a.txt", 10); !errors.Is(err, ErrFileBusy) {
		t.Fatalf("%v", err)
	}
	if n := len(HostDownloadSlot(r.site.Host)); n != 0 {
		t.Fatalf("busy refusal leaked %d download slots", n)
	}
}

func TestOutboxNamesWithASlashAreRefusedBeforeSSH(t *testing.T) {
	r := makeTestRemoteSite(t, "host-slash-1")
	if err := os.MkdirAll(filepath.Join(r.site.Outbox, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(r.site.Outbox, "sub/x.txt"), []byte("x"))
	before := r.tr.calls.Load()
	if _, err := r.site.OutboxStream(bg, "sub/x.txt", 10); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("stream %v", err)
	}
	if _, err := r.site.OutboxRead(bg, "sub/x.txt", 10); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("read %v", err)
	}
	if n := r.tr.calls.Load() - before; n != 0 {
		t.Fatalf("a name with / still ran %d scripts", n)
	}
}

func TestARemoteExistingFolderMustBeAbsolute(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "rel", MinClaude, false)
	_, _, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "existing", Path: "project/docs"}, false)
	if messageOf(err) != "既有資料夾要給絕對路徑" {
		t.Fatalf("%v", err)
	}
}

func TestARemoteExistingFolderMustBeOwnedByTheSSHUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root owns everything")
	}
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "owner", MinClaude, false)
	dir := ""
	for _, c := range []string{"/opt", "/srv", "/mnt", "/media", "/private/var", "/var"} {
		st, err := os.Lstat(c)
		if err != nil || !st.IsDir() || ownedByMe(st) {
			continue
		}
		if _, bad := core.UnsafeRemoteFolderReason(c, f.home, filepath.Join(f.home, ".config/agents-manager")); !bad {
			dir = c
			break
		}
	}
	if dir == "" {
		t.Skip("no directory that only the owner check refuses")
	}
	_, _, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "existing", Path: dir}, false)
	if messageOf(err) != "這個資料夾不是 SSH 登入的使用者擁有的" || workspaceOf(t, e, "b1") != nil {
		t.Fatalf("%v", err)
	}
}

func TestANewRemoteFolderInAnUnsafePlaceIsRefusedAndRemoved(t *testing.T) {
	e := newTestEnv(t, "")
	root := "~/.config/agents-manager"
	e.root = &root
	f := e.fakeHost(t, "new-unsafe", MinClaude, false)
	_, _, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "new", Name: "inside-data"}, false)
	if reasonOf(err) != "bad_share_folder" || workspaceOf(t, e, "b1") != nil {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(f.home, ".config/agents-manager/inside-data")); !os.IsNotExist(err) {
		t.Fatalf("the folder it made must be removed: %v", err)
	}
}
