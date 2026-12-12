package buildremote

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestChangingTargetClearsThePasswordBeforeTheNextProbe(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change map[string]any
	}{
		{"host", map[string]any{"host": "other-host"}},
		{"user", map[string]any{"user": "other-user"}},
		{"port", map[string]any{"ssh_port": 2222}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var calls []string
			exec := func(_ context.Context, cmd string, stdin []byte) (ports.ExecResult, error) {
				calls = append(calls, cmd+string(stdin))
				return ports.ExecResult{Stdout: "Linux x86_64\n"}, nil
			}
			store := startRuntime(t, dir, nil, exec)
			if w := putJSON(t, enabled(map[string]any{"password": "FAKE_OLD_PASSWORD"})); w.Code != http.StatusOK {
				t.Fatal(w.Body)
			}
			w := putJSON(t, enabled(tc.change))
			if w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != false {
				t.Fatalf("save: %d %s", w.Code, w.Body)
			}
			cfg, err := store.Get()
			if err != nil || cfg.Build.Remote.PasswordID == nil || *cfg.Build.Remote.PasswordID != "" {
				t.Fatalf("password id was not cleared: %v", err)
			}
			if files := passwordFiles(t, dir); len(files) != 0 {
				t.Fatalf("old files remain: %v", files)
			}
			w = postTo(serve((*Runtime).test))
			if w.Code != http.StatusOK {
				t.Fatalf("probe %d %s", w.Code, w.Body)
			}
			if strings.Contains(strings.Join(calls, "\n"), "FAKE_OLD_PASSWORD") {
				t.Fatal("old secret was used")
			}
		})
	}
}

func TestSameTargetKeepsPasswordAndExplicitPasswordStillWins(t *testing.T) {
	dir := t.TempDir()
	startRuntime(t, dir, nil, nil)
	if w := putJSON(t, enabled(map[string]any{"password": "FAKE_OLD_PASSWORD"})); w.Code != http.StatusOK {
		t.Fatal(w.Body)
	}
	w := putJSON(t, enabled(map[string]any{"host": "  new-host  ", "max_concurrent": 2}))
	if w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != true {
		t.Fatalf("same target: %s", w.Body)
	}
	if _, pw := pairOnDisk(t, dir); pw != "FAKE_OLD_PASSWORD" {
		t.Fatal("password was not kept")
	}
	w = putJSON(t, enabled(map[string]any{"host": "other-host", "password": "FAKE_NEW_PASSWORD"}))
	if w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != true {
		t.Fatalf("replacement: %s", w.Body)
	}
	if _, pw := pairOnDisk(t, dir); pw != "FAKE_NEW_PASSWORD" {
		t.Fatal("new password was not kept")
	}
	w = putJSON(t, enabled(map[string]any{"host": "third-host", "password": ""}))
	if w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != false || len(passwordFiles(t, dir)) != 0 {
		t.Fatalf("explicit clear: %s", w.Body)
	}
}

func TestLegacyPasswordIsKeptOnlyWhileTheTargetStaysTheSame(t *testing.T) {
	dir := t.TempDir()
	store := startRuntime(t, dir, nil, nil)
	seedRemote(t, store, "new-host", "ci")
	if err := os.WriteFile(filepath.Join(dir, remotecargo.PasswordFileName), []byte(remotecargo.TargetOf(config.BuildRemoteCfg{Host: "new-host", User: "ci"}).PasswordRecord("FAKE_OLD_PASSWORD")), 0600); err != nil {
		t.Fatal(err)
	}
	if w := putJSON(t, enabled(nil)); w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != true {
		t.Fatalf("same: %s", w.Body)
	}
	if w := putJSON(t, enabled(map[string]any{"host": "other-host"})); w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != false {
		t.Fatalf("changed: %s", w.Body)
	}
	cfg, err := store.Get()
	if err != nil || cfg.Build.Remote.PasswordID == nil || *cfg.Build.Remote.PasswordID != "" {
		t.Fatalf("legacy password id was not cleared: %v", err)
	}
	if len(passwordFiles(t, dir)) != 0 {
		t.Fatal("legacy file remains")
	}
}

func TestChangingTargetOnFailedConfigWriteKeepsTheOldPair(t *testing.T) {
	dir := t.TempDir()
	f := &faultFS{LocalFS: localfs.New(), cfgPath: cfgPathIn(dir)}
	startRuntime(t, dir, f, nil)
	if w := putJSON(t, enabled(map[string]any{"password": "FAKE_OLD_PASSWORD"})); w.Code != http.StatusOK {
		t.Fatal(w.Body)
	}
	f.step = "config"
	w := putJSON(t, enabled(map[string]any{"host": "other-host"}))
	f.step = ""
	if w.Code == http.StatusOK {
		t.Fatal("config write unexpectedly succeeded")
	}
	host, pw := pairOnDisk(t, dir)
	if host != "new-host" || pw != "FAKE_OLD_PASSWORD" {
		t.Fatalf("old pair lost: %s", host)
	}
}

func TestClearingAndReplacingTheTargetCannotRestoreTheOldPassword(t *testing.T) {
	dir := t.TempDir()
	startRuntime(t, dir, nil, nil)
	if w := putJSON(t, enabled(map[string]any{"password": "FAKE_OLD_PASSWORD"})); w.Code != http.StatusOK {
		t.Fatal(w.Body)
	}
	w := putJSON(t, map[string]any{"enabled": false, "host": "", "user": ""})
	if w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != false {
		t.Fatalf("disable: %s", w.Body)
	}
	w = putJSON(t, enabled(map[string]any{"host": "other-host"}))
	if w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != false || len(passwordFiles(t, dir)) != 0 {
		t.Fatalf("enable: %s", w.Body)
	}
}

func TestDisabledTargetCannotCarryPasswordToADifferentHost(t *testing.T) {
	dir := t.TempDir()
	startRuntime(t, dir, nil, nil)
	if w := putJSON(t, enabled(map[string]any{"password": "FAKE_OLD_PASSWORD"})); w.Code != http.StatusOK {
		t.Fatal(w.Body)
	}
	if w := putJSON(t, map[string]any{"enabled": false, "host": "new-host", "user": "ci"}); w.Code != http.StatusOK {
		t.Fatal(w.Body)
	}
	w := putJSON(t, enabled(map[string]any{"host": "other-host"}))
	if w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != false || len(passwordFiles(t, dir)) != 0 {
		t.Fatalf("enable: %s", w.Body)
	}
}

type changingTargetStore struct{ ConfigStore }

func (s changingTargetStore) Update(ctx context.Context, edit func(*config.Config) error) error {
	return s.ConfigStore.Update(ctx, func(c *config.Config) error {
		c.Build.Remote.Host = "intervening-host"
		return edit(c)
	})
}

func TestTargetIsComparedWithTheValueInsideTheWriteTransaction(t *testing.T) {
	dir := t.TempDir()
	store := startRuntime(t, dir, nil, nil)
	if w := putJSON(t, enabled(map[string]any{"password": "FAKE_OLD_PASSWORD"})); w.Code != http.StatusOK {
		t.Fatal(w.Body)
	}
	rt := *current.Load()
	rt.Config = changingTargetStore{store}
	out, err := rt.put(context.Background(), settingsInput{Enabled: true, Host: "new-host", User: "ci", SSHPort: 22})
	if err != nil || out["password_set"] != false {
		t.Fatalf("transaction comparison: %v %v", out, err)
	}
	if len(passwordFiles(t, dir)) != 0 {
		t.Fatal("stale password remains")
	}
}

func TestAHostThatDiffersOnlyInCaseIsAnotherTarget(t *testing.T) {
	for _, hosts := range [][2]string{{"local", "LOCAL"}, {"LOCAL", "local"}, {"new-host", "NEW-HOST"}} {
		dir := t.TempDir()
		startRuntime(t, dir, nil, nil)
		if w := putJSON(t, enabled(map[string]any{"host": hosts[0], "password": "FAKE_OLD_PASSWORD"})); w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != true {
			t.Fatalf("%v: %s", hosts, w.Body)
		}
		w := putJSON(t, enabled(map[string]any{"host": hosts[1]}))
		if w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != false || len(passwordFiles(t, dir)) != 0 {
			t.Errorf("%v: the old password followed the new target: %s", hosts, w.Body)
		}
	}
}

func TestBuildPasswordAfterReopeningSettings(t *testing.T) {
	for _, tc := range []struct {
		name, from, to string
		want           bool
	}{
		{"unchanged", "new-host", "new-host", true},
		{"host", "new-host", "other-host", false},
		{"case", "new-host", "NEW-HOST", false},
		{"user", "ci-user", "other-user", false},
		{"port", "ssh_port = 2233", "ssh_port = 2234", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			startRuntime(t, dir, nil, nil)
			const fake = "FAKE_BUILD_PASSWORD"
			w := putJSON(t, enabled(map[string]any{"user": "ci-user", "ssh_port": 2233, "password": fake}))
			if w.Code != http.StatusOK {
				t.Fatal(w.Body)
			}
			path := cfgPathIn(dir)
			raw, err := os.ReadFile(path)
			if err != nil || strings.Count(string(raw), tc.from) != 1 {
				t.Fatalf("unexpected settings: %v", err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(raw), tc.from, tc.to, 1)), 0600); err != nil {
				t.Fatal(err)
			}
			var inputs []string
			startRuntime(t, dir, nil, func(_ context.Context, cmd string, stdin []byte) (ports.ExecResult, error) {
				if cmd == remotecargo.PasswordModeScript {
					return ports.ExecResult{Stdout: "sshpass"}, nil
				}
				inputs = append(inputs, string(stdin))
				return ports.ExecResult{Stdout: "Linux x86_64\n"}, nil
			})
			w = postTo(serve((*Runtime).test))
			want := ""
			if tc.want {
				want = fake
			}
			if len(inputs) != 1 || inputs[0] != want || w.Code != http.StatusOK || decodeBody(t, w)["password_auth"] != tc.want {
				t.Errorf("probe inputs %q, response %d %s", inputs, w.Code, w.Body)
			}
			w = postTo(serve((*Runtime).settings))
			if w.Code != http.StatusOK || decodeBody(t, w)["password_set"] != tc.want {
				t.Errorf("settings %d %s", w.Code, w.Body)
			}
		})
	}
}
