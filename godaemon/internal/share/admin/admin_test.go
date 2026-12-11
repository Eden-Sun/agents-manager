package admin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const adminSeed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1','/tmp/p1','p1','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','b1','claude','tok','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p1','b2','claude','tok','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b3','p1','b3','claude','tok','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b4','p1','b4','claude','tok','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b5','p1','b5','claude','tok','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b6','p1','b6','claude','tok','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b7','p1','b7','claude','tok','t');
`

type testEnv struct {
	store   Store
	conns   map[string]*FencedConn
	root    *string
	base    *string
	mu      sync.Mutex
	marked  []string
	removed []string
	prompts map[string][]byte
	dataDir string
	home    string
}

func newTestEnv(t *testing.T, seed string) *testEnv {
	t.Helper()
	s, _ := testdb.ShadowStore(t, adminSeed+seed)
	return &testEnv{store: Store{DB: s}, conns: map[string]*FencedConn{}, prompts: map[string][]byte{}, dataDir: t.TempDir(), home: t.TempDir()}
}

func (e *testEnv) ShareSiteRow(ctx context.Context, botID string, inc bool) (*SiteRow, error) {
	return e.store.ShareSiteRow(ctx, botID, inc)
}
func (e *testEnv) HostConn(_ context.Context, host string) (*FencedConn, bool) {
	c, ok := e.conns[host]
	return c, ok
}
func (e *testEnv) LocalOutbox(botID string) (string, bool) { return "/local/outbox/" + botID, true }
func (e *testEnv) Instance() (string, bool)                { return "", false }
func (e *testEnv) RemoteWired() error                      { return nil }
func (e *testEnv) ShareBaseURL(context.Context) (*string, error) {
	return e.base, nil
}
func (e *testEnv) FoldersRoot(context.Context) (*string, error) { return e.root, nil }
func (e *testEnv) EnsureInbox(folder string) error {
	return CoreLocalShare{}.EnsureInbox(folder)
}
func (e *testEnv) Instructions(folder string) string { return core.Instructions(folder) }
func (e *testEnv) MarkShareKeep(botID string) {
	e.mu.Lock()
	e.marked = append(e.marked, "+"+botID)
	e.mu.Unlock()
}
func (e *testEnv) UnmarkShareKeep(botID string) {
	e.mu.Lock()
	e.marked = append(e.marked, "-"+botID)
	e.mu.Unlock()
}
func (e *testEnv) InstallPrompt(botID string, data []byte) (string, error) {
	e.prompts[botID] = data
	return "/bots/" + botID + "/" + PromptFile, nil
}

func (e *testEnv) deps() AdminDeps {
	return AdminDeps{Store: e.store, Cfg: e, Local: e, Hosts: e, Home: e.home, DataDir: e.dataDir, RemoveAll: func(p string) error {
		e.removed = append(e.removed, p)
		return os.RemoveAll(p)
	}}
}

func (e *testEnv) keepDeps() KeepDeps { return KeepDeps{Store: e.store, Sites: e, Local: e} }

type fakeHost struct {
	name string
	home string
	conn *FencedConn
	tr   *scriptedTransport
	info *fakeInfo
	ver  *string
	man  *string
	mu   *sync.Mutex
}

func (e *testEnv) fakeHost(t *testing.T, name, version string, managed bool) *fakeHost {
	t.Helper()
	h := newPreflightHost(t, name, version+" (Claude Code)\n", map[bool]string{true: "AM_MS=FOUND\n", false: "AM_MS=NONE\n"}[managed], nil)
	home, _ := h.conn.Auth.Home(context.Background(), h.conn.Fence)
	if err := os.MkdirAll(filepath.Join(home, ".config/agents-manager"), 0o700); err != nil {
		t.Fatal(err)
	}
	e.conns[name] = h.conn
	return &fakeHost{name: name, home: home, conn: h.conn, tr: h.tr, info: h.conn.Info.(*fakeInfo), ver: h.ver, man: h.man, mu: h.mu}
}

func (f *fakeHost) set(version string, managed bool) {
	f.mu.Lock()
	*f.ver = version + " (Claude Code)\n"
	*f.man = map[bool]string{true: "AM_MS=FOUND\n", false: "AM_MS=NONE\n"}[managed]
	f.mu.Unlock()
}

func reasonOf(err error) string {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return ""
	}
	if r, ok := lc.Body["reason"].(string); ok {
		return r
	}
	if r, ok := lc.Body["error"].(string); ok {
		return r
	}
	return ""
}

func workspaceOf(t *testing.T, e *testEnv, botID string) *string {
	t.Helper()
	ws, err := e.store.ShareWorkspace(bg, botID)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func modeOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestANewRemoteFolderIsMadeInTheRemoteHomeWithItsInbox(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "new-ok", MinClaude, false)
	ws, made, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "new", Name: "support"}, false)
	if err != nil || !made {
		t.Fatalf("%v %v", made, err)
	}
	dir, _ := filepath.EvalSymlinks(filepath.Join(f.home, "shared-bots/support"))
	if ws != dir {
		t.Fatalf("%s != %s", ws, dir)
	}
	if m := modeOf(t, filepath.Join(dir, "inbox")); m != 0o700 {
		t.Fatalf("inbox mode %o", m)
	}
	if got := workspaceOf(t, e, "b1"); got == nil || *got != ws {
		t.Fatalf("row %v", got)
	}
}

func TestRemoteExistingFoldersAreCheckedLikeLocalOnes(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "exist", MinClaude, false)
	site := filepath.Join(f.home, "project/docs")
	if err := os.MkdirAll(site, 0o755); err != nil {
		t.Fatal(err)
	}
	ws, made, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "existing", Path: site}, false)
	real, _ := filepath.EvalSymlinks(site)
	if err != nil || made || ws != real {
		t.Fatalf("%q %v %v", ws, made, err)
	}
	for _, d := range []string{".ssh", ".config/agents-manager", ".SSH-like"} {
		_ = os.MkdirAll(filepath.Join(f.home, d), 0o700)
	}
	_ = os.MkdirAll(filepath.Join(f.home, ".Ssh"), 0o700)
	if err := os.Symlink(filepath.Join(f.home, ".ssh"), filepath.Join(f.home, "sneaky")); err != nil {
		t.Fatal(err)
	}
	refused := map[string]string{
		"家目錄":           f.home,
		".ssh":          filepath.Join(f.home, ".ssh"),
		"大小寫不同的 .Ssh":   filepath.Join(f.home, ".Ssh"),
		"資料目錄":          filepath.Join(f.home, ".config/agents-manager"),
		"符號連結指到 ~/.ssh": filepath.Join(f.home, "sneaky"),
		"相對路徑":          "relative/dir",
	}
	bots := []string{"b2", "b3", "b4", "b5", "b6", "b7"}
	i := 0
	for what, p := range refused {
		id := bots[i]
		i++
		_, _, err := ReserveShareBotOn(bg, e.deps(), f.name, id, core.ProfileRestricted, core.ShareFolderIn{Kind: "existing", Path: p}, false)
		if reasonOf(err) != "bad_share_folder" {
			t.Fatalf("%s 應該被擋：%v", what, err)
		}
		if workspaceOf(t, e, id) != nil {
			t.Fatalf("%s 不留列", what)
		}
	}
}

func TestAnExistingRemoteNameIs409UnlessItIsAReplay(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "dup", MinClaude, false)
	if err := os.MkdirAll(filepath.Join(f.home, "shared-bots/dup"), 0o755); err != nil {
		t.Fatal(err)
	}
	folder := core.ShareFolderIn{Kind: "new", Name: "dup"}
	if _, _, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, folder, false); reasonOf(err) != "folder_exists" {
		t.Fatalf("%v", err)
	}
	if workspaceOf(t, e, "b1") != nil {
		t.Fatal("no row")
	}
	ws, made, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, folder, true)
	if err != nil || made || !strings.HasSuffix(ws, "shared-bots/dup") {
		t.Fatalf("%q %v %v", ws, made, err)
	}
}

func TestAFailedReservationOnlyRmdirsTheFolderItMade(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "rollback", MinClaude, false)
	if _, _, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "new", Name: "first"}, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "new", Name: "second"}, false); err == nil {
		t.Fatal("second insert must fail")
	}
	if _, err := os.Stat(filepath.Join(f.home, "shared-bots/second")); !os.IsNotExist(err) {
		t.Fatal("這次建的空資料夾要收掉")
	}
	if _, err := os.Stat(filepath.Join(f.home, "shared-bots/first")); err != nil {
		t.Fatal("之前那一顆不動")
	}
	for _, s := range f.tr.Sent() {
		if strings.Contains(s, "rm -rf") || strings.Contains(s, "rm -r ") {
			t.Fatal("遠端從不 rm -rf")
		}
	}
}

func TestAnUnreachableHostIs409AndWritesNothing(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "down", MinClaude, false)
	f.info.connected.Store(false)
	_, _, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "new", Name: "x"}, false)
	if reasonOf(err) != "share_host_unreachable" {
		t.Fatalf("%v", err)
	}
	if workspaceOf(t, e, "b1") != nil {
		t.Fatal("no row")
	}
	if _, err := os.Stat(filepath.Join(f.home, "shared-bots/x")); !os.IsNotExist(err) {
		t.Fatal("no folder")
	}
	if _, _, err := ReserveShareBotOn(bg, e.deps(), "never-configured", "b2", core.ProfileTrusted, core.ShareFolderIn{Kind: "new", Name: "y"}, false); reasonOf(err) != "share_host_unreachable" {
		t.Fatalf("unknown host: %v", err)
	}
}

func TestPreflightRefusesOldClaudeAndManagedSettingsForRestrictedOnly(t *testing.T) {
	e := newTestEnv(t, "")
	old := e.fakeHost(t, "pf-old", "2.1.287", false)
	if _, _, err := ReserveShareBotOn(bg, e.deps(), old.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "new", Name: "a"}, false); reasonOf(err) != "share_claude_too_old" {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(old.home, "shared-bots/a")); !os.IsNotExist(err) {
		t.Fatal("preflight 不過就不建資料夾")
	}
	site := filepath.Join(old.home, "site")
	_ = os.MkdirAll(site, 0o755)
	if _, _, err := ReserveShareBotOn(bg, e.deps(), old.name, "b1", core.ProfileTrusted, core.ShareFolderIn{Kind: "existing", Path: site}, false); err != nil {
		t.Fatalf("信任分享不查 claude 版本：%v", err)
	}
	managed := e.fakeHost(t, "pf-managed", MinClaude, true)
	if _, _, err := ReserveShareBotOn(bg, e.deps(), managed.name, "b2", core.ProfileRestricted, core.ShareFolderIn{Kind: "new", Name: "m"}, false); reasonOf(err) != "share_managed_settings" {
		t.Fatalf("%v", err)
	}
	site2 := filepath.Join(managed.home, "site2")
	_ = os.MkdirAll(site2, 0o755)
	if _, _, err := ReserveShareBotOn(bg, e.deps(), managed.name, "b2", core.ProfileTrusted, core.ShareFolderIn{Kind: "existing", Path: site2}, false); err != nil {
		t.Fatalf("信任分享不查 managed settings：%v", err)
	}
}

func bindHost(t *testing.T, e *testEnv, host string) {
	t.Helper()
	if err := e.store.DB.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, "UPDATE projects SET host = ? WHERE id = 'p1'", host)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStartingARemoteRestrictedBotRerunsThePreflight(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "start", MinClaude, false)
	bindHost(t, e, f.name)
	ws, made, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "new", Name: "st"}, false)
	if err != nil {
		t.Fatal(err)
	}
	FinishShareBotOn(bg, e.deps(), f.name, "b1", ws, made, true)
	d := PrepareDeps{Store: e.store, Local: e, Sites: e}
	bot := BotRef{ID: "b1", Kind: "claude"}
	got, err := Prepare(bg, d, bot, f.name)
	if err != nil || got == nil || *got != ws {
		t.Fatalf("%v %v", got, err)
	}
	asked := false
	for _, s := range f.tr.Sent() {
		asked = asked || strings.Contains(s, "claude --version")
	}
	if !asked {
		t.Fatal("啟動時也查版本")
	}
	f.set("2.1.100", false)
	if _, err := Prepare(bg, d, bot, f.name); reasonOf(err) != "share_claude_too_old" {
		t.Fatalf("%v", err)
	}
	f.set(MinClaude, true)
	if _, err := Prepare(bg, d, bot, f.name); reasonOf(err) != "share_managed_settings" {
		t.Fatalf("%v", err)
	}
	f.set(MinClaude, false)
	if got, err := Prepare(bg, d, bot, f.name); err != nil || got == nil {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := Prepare(bg, d, BotRef{ID: "b1", Kind: "codex"}, f.name); reasonOf(err) != "unsupported_kind" {
		t.Fatalf("kind: %v", err)
	}
}

func TestTheRemoteSystemPromptIsWrittenPrivatelyAndVerified(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "prompt", MinClaude, false)
	bindHost(t, e, f.name)
	ws, made, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "new", Name: "pr"}, false)
	if err != nil {
		t.Fatal(err)
	}
	FinishShareBotOn(bg, e.deps(), f.name, "b1", ws, made, true)
	env := map[string]any{"AM_OUTBOX": filepath.Join(f.home, ".config/agents-manager/outbox")}
	p, err := InstallPrompt(bg, PrepareDeps{Store: e.store, Local: e, Sites: e}, BotRef{ID: "b1", Kind: "claude"}, f.name, ws, env)
	if err != nil {
		t.Fatal(err)
	}
	wantDir := filepath.Join(f.home, ".config/agents-manager/bots/b1")
	if p != filepath.Join(wantDir, PromptFile) {
		t.Fatalf("%s", p)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if !strings.HasPrefix(text, "你是透過分享連結開放給外部使用者的助理") || strings.HasSuffix(text, "\n") || !strings.Contains(text, ws) {
		t.Fatalf("%.80s", text)
	}
	if modeOf(t, p) != 0o600 || modeOf(t, wantDir) != 0o700 {
		t.Fatal("private modes")
	}
}

func TestRemoteShareRollbackNeverDeletesALocalDirWithTheSamePath(t *testing.T) {
	e := newTestEnv(t, "")
	f := e.fakeHost(t, "rb", MinClaude, false)
	ws, made, err := ReserveShareBotOn(bg, e.deps(), f.name, "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "new", Name: "keepme"}, false)
	if err != nil || !made {
		t.Fatal(err)
	}
	local := t.TempDir()
	keep := filepath.Join(local, "keep.txt")
	if err := os.WriteFile(keep, []byte("must not be deleted"), 0o600); err != nil {
		t.Fatal(err)
	}
	FinishShareBotOn(bg, e.deps(), f.name, "b1", ws, true, false)
	FinishShareBotOn(bg, e.deps(), f.name, "b1", local, true, false)
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("本機 P/keep.txt 仍在")
	}
	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Fatal("遠端 ws 被 rmdir")
	}
	if len(e.removed) != 0 {
		t.Fatalf("遠端回滾不呼叫本機刪除：%v", e.removed)
	}
	if ok, _ := e.store.IsShareBot(bg, "b1"); ok {
		t.Fatal("shared_bots 沒有這顆")
	}
}

func TestLocalReservationAndRollback(t *testing.T) {
	e := newTestEnv(t, "")
	root := filepath.Join(t.TempDir(), "shared")
	e.root = &root
	ws, made, err := ReserveShareBotOn(bg, e.deps(), "local", "b1", core.ProfileRestricted, core.ShareFolderIn{Kind: "new", Name: "loc"}, false)
	if err != nil || !made {
		t.Fatalf("%v %v", made, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "inbox")); err != nil {
		t.Fatal(err)
	}
	FinishRestricted(bg, e.deps(), "b1", ws, true, false)
	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Fatal("rollback removes the folder it made")
	}
	if ok, _ := e.store.IsShareBot(bg, "b1"); ok {
		t.Fatal("rollback deletes the row")
	}
	ws2, made2, err := ReserveShareBotOn(bg, e.deps(), "local", "b2", core.ProfileTrusted, core.ShareFolderIn{Kind: "new", Name: "loc2"}, false)
	if err != nil || !made2 {
		t.Fatal(err)
	}
	FinishRestricted(bg, e.deps(), "b2", ws2, made2, true)
	if len(e.marked) != 1 || e.marked[0] != "+b2" {
		t.Fatalf("marked %v", e.marked)
	}
	if _, _, err := ReserveShareBotOn(bg, e.deps(), "local", "b3", core.ProfileTrusted, core.ShareFolderIn{Kind: "existing", Path: e.home}, false); reasonOf(err) != "bad_share_folder" {
		t.Fatalf("home refused: %v", err)
	}
	if _, _, err := ReserveShareBotOn(bg, e.deps(), "local", "b3", core.ProfileTrusted, core.ShareFolderIn{Kind: "bogus"}, false); reasonOf(err) != "bad_share_folder" {
		t.Fatalf("unknown kind: %v", err)
	}
}

func TestUnwiredAdminDepsFailClosed(t *testing.T) {
	if _, _, err := ReserveShareBotOn(bg, AdminDeps{}, "local", "b1", core.ProfileTrusted, core.ShareFolderIn{Kind: "new", Name: "x"}, false); err == nil {
		t.Fatal("local")
	}
	if _, _, err := ReserveShareBotOn(bg, AdminDeps{}, "rem", "b1", core.ProfileTrusted, core.ShareFolderIn{Kind: "new", Name: "x"}, false); err == nil {
		t.Fatal("remote")
	}
	if _, err := ShareableBot(bg, AdminDeps{}, "b1"); err == nil {
		t.Fatal("shareable")
	}
	if _, err := Prepare(bg, PrepareDeps{}, BotRef{ID: "b1", Kind: "claude"}, "local"); err == nil {
		t.Fatal("prepare")
	}
	if _, err := InstallPrompt(bg, PrepareDeps{}, BotRef{ID: "b1"}, "local", "/w", nil); err == nil {
		t.Fatal("install")
	}
	if err := RevokeBotShare(bg, KeepDeps{}, "b1"); err == nil {
		t.Fatal("revoke")
	}
	if _, err := (Store{}).ShareSiteRow(bg, "b1", false); err == nil {
		t.Fatal("store")
	}
	if _, err := IdentityEnv(bg, nil, ptr("cc1")); err == nil {
		t.Fatal("identity")
	}
	if _, err := (CoreLocalShare{}).InstallPrompt("b1", nil); err == nil {
		t.Fatal("local prompt")
	}
}

func ptr(s string) *string { return &s }

func TestShareableStateAndBaseURL(t *testing.T) {
	e := newTestEnv(t, `INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('b1','trusted','/w','t');
UPDATE bots SET deleted_at = 't' WHERE id = 'b3';`)
	d := e.deps()
	if ok, err := ShareableBot(bg, d, "b1"); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if ok, err := ShareableBot(bg, d, "b2"); err != nil || ok {
		t.Fatalf("%v %v", ok, err)
	}
	var lc *ports.LcError
	if _, err := ShareableBot(bg, d, "b3"); !errors.As(err, &lc) || lc.Kind != ports.LcNotFound {
		t.Fatalf("deleted: %v", err)
	}
	if _, err := BaseURL(bg, d); reasonOf(err) != "share_not_configured" {
		t.Fatalf("%v", err)
	}
	for raw, want := range map[string]string{" https://x.ts.net/ ": "https://x.ts.net", "http://h:1/p": "http://h:1/p", "ftp://x": "", "https://": "", "https://a b": "", "https://a?b": "", "https://a#b": "", "https://a　b": ""} {
		got, ok := ShareBase(&raw)
		if got != want && !(want == "" && !ok) {
			t.Fatalf("%q → %q %v", raw, got, ok)
		}
	}
	base := "https://x.ts.net"
	e.base = &base
	st, err := State(bg, d, "b1")
	if err != nil || st["enabled"] != false || st["url"] != nil {
		t.Fatalf("%v %v", st, err)
	}
	tok, err := core.EnableShare(bg, e.store.DB, "b1")
	if err != nil || tok == nil {
		t.Fatal(err)
	}
	st, _ = State(bg, d, "b1")
	if st["enabled"] != true || st["url"] != base+"/s/"+*tok || st["needs_rotate"] != false {
		t.Fatalf("%v", st)
	}
	if reasonOf(NotShareable("b2")) != "not_shareable" {
		t.Fatal("not_shareable")
	}
}
