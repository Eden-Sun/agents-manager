package buildremote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	testPassword = "pw-never-leaks-7d31"
	uiToken      = "ui-build-remote-token"
	botSeed      = "INSERT INTO projects(id,path,label,created_at) VALUES('p1','/test/p1','p1','t');\nINSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','b1','claude','bot-token','t');\n"
)

type upstreamSpy struct{ hits int }

func (u *upstreamSpy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/healthz" {
		_, _ = w.Write([]byte(`{"ok":true}`))
		return
	}
	u.hits++
	w.WriteHeader(http.StatusTeapot)
}

func cfgPathIn(dir string) string { return filepath.Join(dir, "config.toml") }

func refuseExec(context.Context, string, []byte) (ports.ExecResult, error) {
	return ports.ExecResult{}, errors.New("ssh must not run in this test")
}

func startRuntime(t *testing.T, dir string, files ports.LocalFS, exec func(context.Context, string, []byte) (ports.ExecResult, error)) *config.Store {
	t.Helper()
	if files == nil {
		files = localfs.New()
	}
	if exec == nil {
		exec = refuseExec
	}
	store, err := config.OpenShadowStore(context.Background(), cfgPathIn(dir), files)
	if err != nil {
		t.Fatal(err)
	}
	if err := Configure(Runtime{Config: store, Files: files, DataDir: dir, LocalExec: exec}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Reset)
	return store
}

func seedRemote(t *testing.T, store *config.Store, host, user string) {
	t.Helper()
	err := store.Update(context.Background(), func(c *config.Config) error {
		c.Build.Remote.Host, c.Build.Remote.User = host, user
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func enabled(extra map[string]any) map[string]any {
	m := map[string]any{"enabled": true, "host": "new-host", "user": "ci"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func putJSON(t *testing.T, fields map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPut, "/api/build/remote", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	putSettings(w, r)
	return w
}

func postTo(h http.Handler) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/build/remote/test", nil))
	return w
}

func decodeBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return out
}

type pwFile struct {
	name string
	mode fs.FileMode
}

func passwordFiles(t *testing.T, dir string) []pwFile {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []pwFile
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), remotecargo.PasswordFileName) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, pwFile{name: e.Name(), mode: info.Mode().Perm()})
	}
	return out
}

func pairOnDisk(t *testing.T, dir string) (string, string) {
	t.Helper()
	store, err := config.OpenShadowStore(context.Background(), cfgPathIn(dir), localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := store.Get()
	if err != nil {
		t.Fatal(err)
	}
	secret, ok, err := remotecargo.TargetOf(cfg.Build.Remote).Secret(dir, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		secret = ""
	}
	return cfg.Build.Remote.Host, secret
}

func TestPutSettingsRejectsBadInputWithTheRustMessageAndWritesNothing(t *testing.T) {
	const missing = "remote Cargo 啟用時 host 與 user 都必填（本機執行器 host = \"local\" 不用 user）"
	cases := []struct {
		name   string
		fields map[string]any
		want   string
	}{
		{"enabled without host", enabled(map[string]any{"host": ""}), missing},
		{"enabled without user", enabled(map[string]any{"user": "  "}), missing},
		{"disabled host that starts with a dash", map[string]any{"enabled": false, "host": "-oProxyCommand=x", "user": ""}, "remote Cargo host 含不支援的字元"},
		{"user with shell metacharacters", enabled(map[string]any{"user": "ci$(id)"}), "remote Cargo user 含不支援的字元"},
		{"remote_root with dot-dot", enabled(map[string]any{"remote_root": "a/../b"}), "remote_root 只能使用英數、._-/，不可含 ..，也不可以 - 開頭"},
		{"ssh_port zero", enabled(map[string]any{"ssh_port": 0}), "ssh_port must be 1..65535"},
		{"shared_idle_hours zero", enabled(map[string]any{"shared_idle_hours": 0}), "shared_idle_hours 至少 1（要清就把 max_shared_dirs 設小）"},
		{"max_concurrent above 64", enabled(map[string]any{"max_concurrent": 65}), "max_concurrent 最多 64（0＝依遠端核數與 RAM 自動算）"},
		{"timeout above one day", enabled(map[string]any{"timeout_secs": 86401}), "timeout_secs 最多 86400 秒（0＝不設上限）"},
		{"host characters are checked before ssh_port", enabled(map[string]any{"host": "h;id", "ssh_port": 0}), "remote Cargo host 含不支援的字元"},
		{"enabled and user are checked before host characters", map[string]any{"enabled": true, "host": "h;id", "user": ""}, missing},
		{"ssh_port is checked before the three limits", enabled(map[string]any{"ssh_port": 0, "shared_idle_hours": 0, "max_concurrent": 65, "timeout_secs": 86401}), "ssh_port must be 1..65535"},
		{"shared_idle_hours is checked before max_concurrent and timeout_secs", enabled(map[string]any{"ssh_port": 22, "shared_idle_hours": 0, "max_concurrent": 65, "timeout_secs": 86401}), "shared_idle_hours 至少 1（要清就把 max_shared_dirs 設小）"},
		{"max_concurrent is checked before timeout_secs", enabled(map[string]any{"ssh_port": 22, "max_concurrent": 65, "timeout_secs": 86401}), "max_concurrent 最多 64（0＝依遠端核數與 RAM 自動算）"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			store := startRuntime(t, dir, nil, nil)
			seedRemote(t, store, "old-host", "")
			c.fields["password"] = testPassword
			w := putJSON(t, c.fields)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", w.Code, w.Body)
			}
			if got := decodeBody(t, w)["message"]; got != c.want {
				t.Fatalf("message = %v, want %q", got, c.want)
			}
			if host, _ := pairOnDisk(t, dir); host != "old-host" {
				t.Fatalf("config host = %q after a rejected request", host)
			}
			if files := passwordFiles(t, dir); len(files) != 0 {
				t.Fatalf("a rejected request staged password files: %v", files)
			}
		})
	}
}

func TestPutSettingsAllowsDisablingWithoutHostAndLocalWithoutUser(t *testing.T) {
	dir := t.TempDir()
	startRuntime(t, dir, nil, nil)
	for _, fields := range []map[string]any{
		{"enabled": false, "host": "", "user": ""},
		{"enabled": true, "host": "local", "user": ""},
	} {
		if w := putJSON(t, fields); w.Code != http.StatusOK {
			t.Fatalf("%v: status = %d, want 200: %s", fields, w.Code, w.Body)
		}
	}
}

func TestPutSettingsAnswersPasswordSetAndNeverEchoesThePassword(t *testing.T) {
	dir := t.TempDir()
	startRuntime(t, dir, nil, nil)
	w := putJSON(t, enabled(map[string]any{"password": testPassword}))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), testPassword) {
		t.Fatalf("PUT answer echoes the password: %s", w.Body)
	}
	if got := decodeBody(t, w)["password_set"]; got != true {
		t.Fatalf("password_set = %v, want true", got)
	}
	get := httptest.NewRecorder()
	serve((*Runtime).settings).ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/build/remote", nil))
	if strings.Contains(get.Body.String(), testPassword) {
		t.Fatalf("GET answer echoes the password: %s", get.Body)
	}
	raw, err := os.ReadFile(cfgPathIn(dir))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), testPassword) {
		t.Fatal("config.toml holds the password")
	}
}

func TestPutSettingsKeepsClearsOrReplacesThePasswordAsAsked(t *testing.T) {
	dir := t.TempDir()
	store := startRuntime(t, dir, nil, nil)
	seedRemote(t, store, "b", "ci")
	legacy := filepath.Join(dir, remotecargo.PasswordFileName)
	if err := os.WriteFile(legacy, []byte(remotecargo.TargetOf(config.BuildRemoteCfg{Host: "b", User: "ci"}).PasswordRecord("legacy-pw\n")), 0o600); err != nil {
		t.Fatal(err)
	}

	if w := putJSON(t, enabled(map[string]any{"host": "b"})); w.Code != http.StatusOK {
		t.Fatalf("keep: status = %d: %s", w.Code, w.Body)
	}
	if _, secret := pairOnDisk(t, dir); secret != "legacy-pw" {
		t.Fatalf("keep: secret = %q, want the legacy file's password", secret)
	}
	if files := passwordFiles(t, dir); len(files) != 1 || files[0].name != remotecargo.PasswordFileName {
		t.Fatalf("keep: files = %v, want only the legacy file", files)
	}

	if w := putJSON(t, enabled(map[string]any{"password": "pw2"})); w.Code != http.StatusOK {
		t.Fatalf("replace: status = %d: %s", w.Code, w.Body)
	}
	files := passwordFiles(t, dir)
	if len(files) != 1 || files[0].mode != 0o600 || !strings.HasPrefix(files[0].name, remotecargo.PasswordFileName+".") {
		t.Fatalf("replace: files = %v, want one private id file and no legacy file", files)
	}
	if _, secret := pairOnDisk(t, dir); secret != "pw2" {
		t.Fatalf("replace: secret = %q, want pw2", secret)
	}

	if w := putJSON(t, enabled(nil)); w.Code != http.StatusOK {
		t.Fatalf("keep after replace: status = %d: %s", w.Code, w.Body)
	}
	if _, secret := pairOnDisk(t, dir); secret != "pw2" {
		t.Fatalf("keep after replace: secret = %q, want pw2", secret)
	}

	if w := putJSON(t, enabled(map[string]any{"password": ""})); w.Code != http.StatusOK {
		t.Fatalf("clear: status = %d: %s", w.Code, w.Body)
	}
	if files := passwordFiles(t, dir); len(files) != 0 {
		t.Fatalf("clear: files = %v, want none", files)
	}
	if got := decodeBody(t, putJSON(t, enabled(map[string]any{"password": ""})))["password_set"]; got != false {
		t.Fatalf("clear: password_set = %v, want false", got)
	}
}

func TestPutSettingsReportsAHandEditedConfigAsConflictAndWritesNothing(t *testing.T) {
	dir := t.TempDir()
	cfgPath := cfgPathIn(dir)
	f := &faultFS{LocalFS: localfs.New(), cfgPath: cfgPath}
	store := startRuntime(t, dir, f, nil)
	seedRemote(t, store, "old-host", "")
	if err := os.WriteFile(filepath.Join(dir, remotecargo.PasswordFileName), []byte("old-pw"), 0o600); err != nil {
		t.Fatal(err)
	}
	hand, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	edited := string(hand) + "# hand edit\n"
	f.onLock = func() {
		if err := f.LocalFS.WriteFileAtomic(context.Background(), cfgPath, []byte(edited), 0o600); err != nil {
			t.Error(err)
		}
	}

	w := putJSON(t, enabled(map[string]any{"password": "new-pw"}))
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", w.Code, w.Body)
	}
	body := decodeBody(t, w)
	if body["reason"] != "config_changed_on_disk" || body["config_written"] != false || body["retryable"] != true {
		t.Fatalf("conflict body = %v", body)
	}
	if body["message"] != "config.toml 在這次寫入之前被手改了，這次沒有寫入；請重送同一個請求" {
		t.Fatalf("conflict message = %v", body["message"])
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != edited {
		t.Fatal("the hand edit was overwritten")
	}
	files := passwordFiles(t, dir)
	if len(files) != 1 || files[0].name != remotecargo.PasswordFileName || files[0].mode != 0o600 {
		t.Fatalf("files = %v, want only the old private password file", files)
	}
}

func TestPutSettingsKeepsThePasswordOutOfTheLog(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	dir := t.TempDir()
	f := &faultFS{LocalFS: localfs.New(), cfgPath: cfgPathIn(dir)}
	store := startRuntime(t, dir, f, nil)
	seedRemote(t, store, "old-host", "")
	if err := os.WriteFile(filepath.Join(dir, remotecargo.PasswordFileName), []byte("old-pw"), 0o600); err != nil {
		t.Fatal(err)
	}

	f.step = "cleanup"
	if w := putJSON(t, enabled(map[string]any{"password": testPassword})); w.Code != http.StatusOK {
		t.Fatalf("cleanup failure: status = %d: %s", w.Code, w.Body)
	}
	if !strings.Contains(buf.String(), "清掉沒在用的舊密碼檔失敗") {
		t.Fatalf("the log capture missed the cleanup warning, so the check below proves nothing: %q", buf.String())
	}

	f.step = "renamed"
	if w := putJSON(t, enabled(map[string]any{"password": testPassword})); w.Code != http.StatusBadGateway {
		t.Fatalf("renamed failure: status = %d: %s", w.Code, w.Body)
	}
	if strings.Contains(buf.String(), testPassword) {
		t.Fatalf("the password reached the log:\n%s", buf.String())
	}
}

func configAndPasswordFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		if e.Name() != "config.toml" && !strings.HasPrefix(e.Name(), remotecargo.PasswordFileName) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(raw)
	}
	return out
}

func TestBotWritesAreForwardedToRustAndChangeNothing(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		body   map[string]any
	}{
		{"PUT settings", http.MethodPut, "/api/build/remote", enabled(map[string]any{"password": testPassword})},
		{"POST test", http.MethodPost, "/api/build/remote/test", nil},
		{"POST install-toolchain", http.MethodPost, "/api/build/remote/install-toolchain", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(deps.P2GroupsEnv, Group)
			dataDir, handle := testdb.Fresh(t, botSeed)
			up := &upstreamSpy{}
			deps.Configure(deps.Deps{DB: handle, DataDir: dataDir, UIToken: auth.Fixed(uiToken), Upstream: up})
			t.Cleanup(deps.Reset)
			execs := 0
			exec := func(ctx context.Context, line string, stdin []byte) (ports.ExecResult, error) {
				execs++
				return refuseExec(ctx, line, stdin)
			}
			store := startRuntime(t, dataDir, nil, exec)
			seedRemote(t, store, "old-host", "")
			if err := os.WriteFile(filepath.Join(dataDir, remotecargo.PasswordFileName), []byte("old-pw"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := configAndPasswordFiles(t, dataDir)

			var raw []byte
			if c.body != nil {
				var err error
				if raw, err = json.Marshal(c.body); err != nil {
					t.Fatal(err)
				}
			}
			r := httptest.NewRequest(c.method, c.path, bytes.NewReader(raw))
			r.Header.Set("X-AM-Bot-Id", "b1")
			r.Header.Set("X-AM-Bot-Token", "bot-token")
			w := httptest.NewRecorder()
			routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)

			if up.hits != 1 {
				t.Fatalf("bot request must be forwarded to Rust, which refuses bots (UserOnly); hits = %d, status = %d", up.hits, w.Code)
			}
			if execs != 0 {
				t.Fatalf("a bot request reached the local exec %d times", execs)
			}
			if after := configAndPasswordFiles(t, dataDir); !maps.Equal(before, after) {
				t.Fatalf("a bot request changed config or password files:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

func TestTestAndInstallFailuresAnswer502WithTheSSHReason(t *testing.T) {
	dir := t.TempDir()
	var result ports.ExecResult
	var execErr error
	exec := func(context.Context, string, []byte) (ports.ExecResult, error) { return result, execErr }
	store := startRuntime(t, dir, nil, exec)

	w := postTo(serve((*Runtime).test))
	if w.Code != http.StatusBadRequest || decodeBody(t, w)["message"] != "remote Cargo host 尚未設定" {
		t.Fatalf("unset host: status = %d: %s", w.Code, w.Body)
	}

	seedRemote(t, store, "builder", "ci")
	result = ports.ExecResult{ExitCode: 255, Stderr: "Permission denied (publickey).\n"}
	w = postTo(serve((*Runtime).test))
	if w.Code != http.StatusBadGateway || decodeBody(t, w)["error"] != "upstream" {
		t.Fatalf("probe exit 255: status = %d: %s", w.Code, w.Body)
	}
	if got := decodeBody(t, w)["message"]; got != "ssh probe failed (exit Some(255)): Permission denied (publickey)." {
		t.Fatalf("probe message = %v", got)
	}

	result = ports.ExecResult{ExitCode: 1, Stdout: "boom\n"}
	w = postTo(serve((*Runtime).install))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("install exit 1: status = %d: %s", w.Code, w.Body)
	}
	if got := decodeBody(t, w)["message"]; got != "rustup install failed (exit Some(1)): boom" {
		t.Fatalf("install message = %v", got)
	}

	result, execErr = ports.ExecResult{}, errors.New("dial tcp: i/o timeout")
	w = postTo(serve((*Runtime).test))
	if w.Code != http.StatusBadGateway || decodeBody(t, w)["message"] != "dial tcp: i/o timeout" {
		t.Fatalf("exec error: status = %d: %s", w.Code, w.Body)
	}
}

func TestTestEndpointPassesThePasswordOnStdinAndNeverInTheShellLine(t *testing.T) {
	cases := []struct {
		name       string
		modeOutput string
		wantInLine string
	}{
		{"sshpass", "sshpass\n", "$(cat)"},
		{"askpass", "OpenSSH_9.6p1 Ubuntu\n", "AM_SSH_PASSWORD=$(cat)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			var lines []string
			var stdins [][]byte
			exec := func(_ context.Context, line string, stdin []byte) (ports.ExecResult, error) {
				if line == remotecargo.PasswordModeScript {
					return ports.ExecResult{Stdout: c.modeOutput}, nil
				}
				lines = append(lines, line)
				stdins = append(stdins, stdin)
				return ports.ExecResult{Stdout: "Linux x86_64\n"}, nil
			}
			startRuntime(t, dir, nil, exec)
			if w := putJSON(t, enabled(map[string]any{"password": testPassword})); w.Code != http.StatusOK {
				t.Fatalf("put: status = %d: %s", w.Code, w.Body)
			}
			w := postTo(serve((*Runtime).test))
			if w.Code != http.StatusOK {
				t.Fatalf("test: status = %d: %s", w.Code, w.Body)
			}
			if len(lines) != 1 {
				t.Fatalf("probe ran %d times, want 1", len(lines))
			}
			if strings.Contains(lines[0], testPassword) {
				t.Fatalf("the password is in the shell line: %s", lines[0])
			}
			if !strings.Contains(lines[0], c.wantInLine) {
				t.Fatalf("shell line does not read the password from stdin (%s): %s", c.wantInLine, lines[0])
			}
			if string(stdins[0]) != testPassword {
				t.Fatalf("stdin = %q, want the password", stdins[0])
			}
			if strings.Contains(w.Body.String(), testPassword) {
				t.Fatalf("the test answer echoes the password: %s", w.Body)
			}
		})
	}
}
