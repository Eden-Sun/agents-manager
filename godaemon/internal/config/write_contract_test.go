package config_test

import (
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

const contractSections = `[server]
listen = '127.0.0.1:9' # local
herdr_session = "mine"

[build]
max_concurrent = 2
cargo_jobs = 2
test_threads = 8
lease_ttl_secs = 180

[build.remote]
enabled = false
host = ""
user = ""
ssh_port = 22
remote_root = ".cache/agents-manager/remote-cargo"
cargo_jobs = 4
test_threads = 8
timeout_secs = 720
shared_idle_hours = 3
max_shared_dirs = 12
max_shared_gb = 20
max_concurrent = 0
`

const contractProject = `[[projects]]
id = "pn"
path = "/pn"
label = "pn"
mode = "parent_child"
host = "local"
`

const contractBot = `[[projects.bots]]
id = "bn"
name = "new"
kind = "codex"
manager_use = true
args = []
autostart = false
inject_hooks = true
auto_approve = true
`

func checkContractBytes(t *testing.T, path, want string) {
	t.Helper()
	if got := string(mustRead(t, path)); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestStoreConvertsProjectAndBotArraysWithoutChangingTheirNeighbors(t *testing.T) {
	const prefix = "# keep\nfuture.flag  = true # dotted\n"
	const empty = "bots = []\n"
	const project = contractProject + empty
	const bot = contractProject + "\n" + contractBot
	for _, tc := range []struct{ op, before, after string }{
		{"project_add", "projects = []\n", "\n" + project},
		{"projects_clear", "\n" + project, "projects = []\n"},
		{"bot_add", "\n" + project, "\n" + bot},
		{"bots_clear", "\n" + bot, "\n" + project},
	} {
		t.Run(tc.op, func(t *testing.T) {
			path := scratch(t, prefix+tc.before+contractSections)
			s := openStore(t, path)
			if err := s.Update(t.Context(), func(c *config.Config) error { return applyGoldenOp(c, tc.op) }); err != nil {
				t.Fatal(err)
			}
			checkContractBytes(t, path, prefix+tc.after+contractSections)
		})
	}
}

func TestStoreDeletesOnlyOnePolicyKeyBesideDatesAndAnEmptyOverride(t *testing.T) {
	const remove = "drop = 3\n"
	const settings = `# worker settings
[projects.bots.runtime_override] # intentionally empty

[projects.role_policy]
` + remove + `keep = 'yes' # still here

[future]
at = 2026-12-12T01:02:03Z # keep
day = 2026-12-12
nested = [[1,  2], ['a', ['b']], []]
`
	body := contractSections + "\n" + contractProject + "\n" + contractBot + "\n" + settings
	path := scratch(t, "\ufeff"+body)
	s := openStore(t, path)
	if err := s.Update(t.Context(), func(c *config.Config) error {
		delete(c.Projects[0].RolePolicy, "drop")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	checkContractBytes(t, path, strings.Replace(body, remove, "", 1))
}

func TestStoreEditsOnlyOneFieldInTheFullDefaultFile(t *testing.T) {
	path := scratch(t, "")
	s := openStore(t, path)
	before := string(mustRead(t, path))
	want := strings.Replace(before, `herdr_session = "agents-manager"`, `herdr_session = "edited"`, 1)
	if want == before {
		t.Fatal("default session missing")
	}
	if err := s.Update(t.Context(), setHerdr("edited")); err != nil {
		t.Fatal(err)
	}
	checkContractBytes(t, path, want)
}

func TestUndoRestoresTwoProjectsAfterAnExternalEditWithoutAFinalNewline(t *testing.T) {
	project := func(id string) string {
		return "\n# project " + id + "\n" + strings.ReplaceAll(contractProject, "pn", id) + "bots = []\nfuture = '" + id + "' # keep\n"
	}
	first := contractSections + project("a")
	removed := project("b") + project("c")
	path := scratch(t, strings.TrimSuffix(first+removed, "\n"))
	s := openStore(t, path)
	change, err := s.Change(t.Context(), func(c *config.Config) error {
		c.Projects = c.Projects[:1]
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	checkContractBytes(t, path, first)
	manual := strings.Replace(first, `"mine"`, "'theirs' # concurrent", 1)
	externalWrite(t, path, strings.TrimSuffix(manual, "\n"))
	if err := s.Undo(t.Context(), change); err != nil {
		t.Fatal(err)
	}
	checkContractBytes(t, path, manual+removed)
}

func TestStoreRejectsAnInexactIntegerAndKeepsTheLastGoodConfig(t *testing.T) {
	const good = "[server]\nherdr_session = 'mine'\n[build.remote]\nmax_load = 9007199254740991\n"
	const bad = "[server]\nherdr_session = 'broken'\n[build.remote]\nmax_load = 9007199254740993\n"
	path := scratch(t, good)
	s := openStore(t, path)
	before, err := s.Get()
	if err != nil || before.Build.Remote.MaxLoad != 1<<53-1 {
		t.Fatalf("safe integer: max_load=%v err=%v", before.Build.Remote.MaxLoad, err)
	}
	externalWrite(t, path, bad)
	if _, err := config.Load(filepath.Dir(path)); err == nil {
		t.Error("inexact integer was accepted")
	}
	called := false
	err = s.Update(t.Context(), func(*config.Config) error {
		called = true
		return nil
	})
	if err == nil || called {
		t.Errorf("invalid reload: err=%v called=%t", err, called)
	}
	got, err := s.Get()
	if err != nil || !config.Equal(got, before) {
		t.Fatalf("last good configuration lost: %v", err)
	}
	checkContractBytes(t, path, bad)
}

func TestStoreRefusesToRewriteAFileContainingNaN(t *testing.T) {
	const text = "# keep\n[build.remote]\nmax_load = nan # unknown\n"
	path := scratch(t, text)
	s := openStore(t, path)
	err := s.Update(t.Context(), setHerdr("edited"))
	if !errors.Is(err, config.ErrUnportedRewrite) {
		t.Fatalf("expected unsafe rewrite refusal, got %v", err)
	}
	checkContractBytes(t, path, text)
	got, err := s.Get()
	if err != nil || !math.IsNaN(got.Build.Remote.MaxLoad) || got.Server.HerdrSession != config.DefaultConfig().Server.HerdrSession {
		t.Fatalf("unexpected state after refusal: %v", err)
	}
}
