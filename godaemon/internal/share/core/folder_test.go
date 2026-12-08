package core

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestDangerousFoldersAreRefused(t *testing.T) {
	home := "/home/u"
	data := "/home/u/.config/agents-manager"
	for _, c := range []struct {
		path string
		bad  bool
	}{
		{"/", true},
		{"/home", true},
		{"/home/u", true},
		{"/home/u/.config", true},
		{"/home/u/.config/agents-manager/outbox", true},
		{"/home/u/.ssh", true},
		{"/home/u/.claude-cc1/projects", true},
		{"/etc/nginx", true},
		{"/home/u/.gemini", true},
		{"/home/u/.gemini/antigravity-cli", true},
		{"/home/u/project/site", false},
		{"/home/u/shared-bots/support", false},
		{"/srv/docs", false},
		{"/home/u/.configs-not", false},
		{"/home/u/.gemini-notes", false},
		{"/home/u/Library", true},
		{"/home/u/Library/Application Support/Google/Chrome", true},
		{"/home/u/.azure", true},
		{"/home/u/.password-store/work", true},
		{"/home/u/.mozilla/firefox", true},
		{"/home/u/project/Library", false},
		{"/home/u/Library-notes", false},
		{"/srv/Library", false},
	} {
		_, bad := UnsafeFolderReason(c.path, home, data)
		if bad != c.bad {
			t.Fatalf("%s: got %v want %v", c.path, bad, c.bad)
		}
	}
}

func TestRemoteRootFollowsTheRemoteHomeOnlyForTildePaths(t *testing.T) {
	s := func(v string) *string { return &v }
	if got := RemoteFolderRoot(nil, "/home/mac_builder"); got != "/home/mac_builder/shared-bots" {
		t.Fatal(got)
	}
	if got := RemoteFolderRoot(s("~/kefu"), "/home/mac_builder"); got != "/home/mac_builder/kefu" {
		t.Fatal(got)
	}
	if got := RemoteFolderRoot(s("  ~/kefu/  "), "/home/mac_builder/"); got != "/home/mac_builder/kefu/" {
		t.Fatal(got)
	}
	if got := RemoteFolderRoot(s("/Users/me/shared-bots"), "/home/mac_builder"); got != "/home/mac_builder/shared-bots" {
		t.Fatal(got)
	}
	if got := RemoteFolderRoot(s(""), "/"); got != "/shared-bots" {
		t.Fatal(got)
	}
}

func TestNewFolderNamesArePlain(t *testing.T) {
	long := make([]byte, 65)
	for i := range long {
		long[i] = 'x'
	}
	for _, ok := range []string{"support", "kefu", "a.b_c-1"} {
		if err := CheckNewFolderName(ok); err != nil {
			t.Fatalf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", ".hidden", "..", "a/b", "-x", "a b", string(long)} {
		if err := CheckNewFolderName(bad); err == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
}

func TestNewFolderNeverReusesAnExistingOneAndExistingOnesResolveSymlinks(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	data := filepath.Join(home, ".config", "agents-manager")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "shared-bots")
	made, err := CreateNewFolder(root, "support", home, data)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(made); err != nil || !st.IsDir() {
		t.Fatalf("made folder: %v", err)
	}
	_, err = CreateNewFolder(root, "support", home, data)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		t.Fatalf("same-name folder must be a conflict, got %v", err)
	}
	if err := os.Symlink(data, filepath.Join(home, "sneaky")); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckExistingFolder(filepath.Join(home, "sneaky"), home, data); err == nil {
		t.Fatal("a symlink into the data directory must be refused")
	}
	if _, err := CheckExistingFolder("relative/path", home, data); err == nil {
		t.Fatal("a relative path must be refused")
	}
	proj := filepath.Join(home, "project", "site")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := CheckExistingFolder(proj, home, data)
	want, _ := filepath.EvalSymlinks(proj)
	if err != nil || got != want {
		t.Fatalf("got %q %v want %q", got, err, want)
	}
}

func TestOnlyDaemonCreatedWorkspacesAreTrashable(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	data := filepath.Join(home, ".config", "agents-manager")
	root := filepath.Join(base, "folders")
	for _, d := range []string{data, root, filepath.Join(base, "project", "site")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rootS := root
	owned := func(ws string) (string, bool) { return DaemonOwnedWorkspace(data, &rootS, home, ws) }

	made, err := CreateNewFolder(root, "support", home, data)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := owned(made); !ok || got != made {
		t.Fatalf("made folder: %q %v", got, ok)
	}
	if _, ok := owned(filepath.Join(base, "project", "site")); ok {
		t.Fatal("an existing project folder is not daemon-owned")
	}
	if err := os.MkdirAll(filepath.Join(made, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := owned(filepath.Join(made, "sub")); ok {
		t.Fatal("a subfolder of a share folder is not daemon-owned")
	}
	if _, ok := owned(root); ok {
		t.Fatal("the root itself is not daemon-owned")
	}
	defaultMade, err := CreateNewFolder(filepath.Join(home, "shared-bots"), "kefu", home, data)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := DaemonOwnedWorkspace(data, nil, home, defaultMade); !ok {
		t.Fatal("folder under the default root must be owned")
	}
	if _, ok := DaemonOwnedWorkspace(data, nil, home, made); ok {
		t.Fatal("folder outside the default root must not be owned")
	}
	legacy := filepath.Join(data, "shared-bots", "b1", "workspace")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := owned(legacy); !ok || got != legacy {
		t.Fatalf("legacy: %q %v", got, ok)
	}
	for _, bad := range []string{
		filepath.Join(data, "shared-bots", "b1", "other"),
		filepath.Join(data, "shared-bots", "b1", "x", "workspace"),
		data + "/shared-bots/b1/../b1/workspace",
	} {
		if _, ok := owned(bad); ok {
			t.Fatalf("%s must not be owned", bad)
		}
	}
	if err := os.Symlink(filepath.Join(base, "project", "site"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, ok := owned(filepath.Join(root, "link")); ok {
		t.Fatal("a symlink is not daemon-owned")
	}
	if _, ok := DaemonOwnedWorkspace(data, &rootS, home, "relative/support"); ok {
		t.Fatal("a relative path is not daemon-owned")
	}
	etc := "/etc"
	if _, ok := DaemonOwnedWorkspace(data, &etc, home, "/etc/foo"); ok {
		t.Fatal("/etc is not daemon-owned")
	}
}

func TestCaseFoldingFollowsThePlatformForSensitiveFolders(t *testing.T) {
	for _, c := range []struct {
		path string
		home string
		data string
		goos string
		bad  bool
	}{
		{"/Users/u/.SSH", "/Users/u", "/Users/u/.config/agents-manager", "darwin", true},
		{"/Users/u/.Config", "/Users/u", "/Users/u/.config/agents-manager", "darwin", true},
		{"/Users/u/library", "/Users/u", "/Users/u/.config/agents-manager", "darwin", true},
		{"/Users/u/LIBRARY/Mail", "/Users/u", "/Users/u/.config/agents-manager", "darwin", true},
		{"/Users/u/.CLAUDE-cc1/projects", "/Users/u", "/Users/u/.config/agents-manager", "darwin", true},
		{"/users/u", "/Users/u", "/Users/u/.config/agents-manager", "darwin", true},
		{"/users", "/Users/u", "/Users/u/.config/agents-manager", "darwin", true},
		{"/library", "/Users/u", "/Users/u/.config/agents-manager", "darwin", true},
		{"/ETC/nginx", "/Users/u", "/Users/u/.config/agents-manager", "darwin", true},
		{"/SRV/AGM-DATA/outbox", "/Users/u", "/srv/agm-data", "darwin", true},
		{"/Users/u/project/library", "/Users/u", "/Users/u/.config/agents-manager", "darwin", false},
		{"/Users/u/.SSH-notes", "/Users/u", "/Users/u/.config/agents-manager", "darwin", false},
		{"/Users/u/project/site", "/Users/u", "/Users/u/.config/agents-manager", "darwin", false},
		{"/Users/u/.SSH", "/Users/u", "/Users/u/.config/agents-manager", "linux", false},
		{"/users/u", "/Users/u", "/Users/u/.config/agents-manager", "linux", false},
		{"/library", "/home/u", "/home/u/.config/agents-manager", "linux", false},
		{"/home/u/.SSH", "/home/u", "/home/u/.config/agents-manager", "linux", false},
		{"/home/u/.ssh", "/home/u", "/home/u/.config/agents-manager", "linux", true},
	} {
		_, bad := unsafeFolderReason(c.path, c.home, c.data, c.goos)
		if bad != c.bad {
			t.Errorf("%s on %s under %s: refused=%v, want %v", c.path, c.goos, c.home, bad, c.bad)
		}
	}
}
