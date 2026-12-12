//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

type cmpTarget struct {
	BaseURL string
	UIToken string
	DataDir string
	CfgPath string
}

func startRustCmpTarget(t *testing.T, bin string) cmpTarget {
	t.Helper()
	home := t.TempDir()
	described := filepath.Join(home, "target.json")
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	daemonDir := filepath.Join(repoRoot, "daemon")
	cmd := exec.Command(bin, "serve_a_contract_target", "--ignored")
	cmd.Dir = daemonDir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + home,
		"TMPDIR=" + home,
		"AM_CONTRACT_TARGET=" + described,
		"CARGO_MANIFEST_DIR=" + daemonDir,
	}
	logPath := filepath.Join(home, "rust.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start rust cmp binary: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = os.Remove(described)
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
	})
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			raw, _ := os.ReadFile(logPath)
			t.Fatalf("rust cmp exited early:\n%s", raw)
		default:
		}
		if raw, err := os.ReadFile(described); err == nil && len(raw) > 0 {
			var info struct {
				BaseURL string `json:"base_url"`
				UIToken string `json:"ui_token"`
				DataDir string `json:"data_dir"`
			}
			if json.Unmarshal(raw, &info) == nil && info.BaseURL != "" && info.UIToken != "" {
				return cmpTarget{
					BaseURL: info.BaseURL,
					UIToken: info.UIToken,
					DataDir: info.DataDir,
					CfgPath: filepath.Join(info.DataDir, "config.toml"),
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	raw, _ := os.ReadFile(logPath)
	t.Fatalf("timed out waiting for rust target.json:\n%s", raw)
	return cmpTarget{}
}

func syncSeededRustConfig(t *testing.T, rust cmpTarget) {
	t.Helper()
	code, body := doCmpHTTP(t, rust.BaseURL, rust.UIToken, http.MethodGet, "/api/state", "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/state = %d %s", code, body)
	}
	var st struct {
		Projects []struct {
			ID    string `json:"id"`
			Path  string `json:"path"`
			Label string `json:"label"`
			Host  string `json:"host"`
			Bots  []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				Kind string `json:"kind"`
			} `json:"bots"`
		} `json:"projects"`
		Bots []struct {
			ID        string `json:"id"`
			ProjectID string `json:"project_id"`
			Name      string `json:"name"`
			Kind      string `json:"kind"`
		} `json:"bots"`
	}
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("decode /api/state: %v", err)
	}
	orig, err := os.ReadFile(rust.CfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	buf.WriteString("# cmp-keep-comment\n")
	for _, line := range strings.Split(string(orig), "\n") {
		if strings.TrimSpace(line) == "projects = []" {
			continue
		}
		buf.WriteString(line)
		buf.WriteByte('\n')
	}
	for _, p := range st.Projects {
		host := p.Host
		if host == "" {
			host = "local"
		}
		buf.WriteString(fmt.Sprintf("\n[[projects]]\nid = %q\npath = %q\nlabel = %q\nhost = %q\n", p.ID, p.Path, p.Label, host))
		for _, b := range p.Bots {
			buf.WriteString(fmt.Sprintf("\n[[projects.bots]]\nid = %q\nname = %q\nkind = %q\n", b.ID, b.Name, b.Kind))
		}
		for _, b := range st.Bots {
			if b.ProjectID != p.ID {
				continue
			}
			buf.WriteString(fmt.Sprintf("\n[[projects.bots]]\nid = %q\nname = %q\nkind = %q\n", b.ID, b.Name, b.Kind))
		}
	}
	if err := os.WriteFile(rust.CfgPath, []byte(buf.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func doCmpHTTP(t *testing.T, baseURL, token, method, path, contentType string, body []byte) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, strings.TrimRight(baseURL, "/")+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-AM-Token", token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, got
}

func runCmpSuite(t *testing.T, label, baseURL, token, dataDir, cfgPath string) {
	t.Helper()
	origCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("%s read config.toml: %v", label, err)
	}
	if !strings.Contains(string(origCfg), "# cmp-keep-comment") {
		if err := os.WriteFile(cfgPath, append([]byte("# cmp-keep-comment\n"), origCfg...), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	proj1 := t.TempDir()
	proj2 := t.TempDir()

	c, b := doCmpHTTP(t, baseURL, token, http.MethodPost, "/api/projects", "application/json", []byte(`{"path":"`+proj1+`","label":"cmp-proj","host":"local"}`))
	if c != http.StatusOK && c != http.StatusCreated {
		t.Fatalf("%s POST /api/projects = %d %s", label, c, b)
	}
	var projResp struct {
		ProjectID string `json:"project_id"`
	}
	if err := json.Unmarshal(b, &projResp); err != nil || projResp.ProjectID == "" {
		t.Fatalf("%s project_id decode %s: %v", label, b, err)
	}
	projID := projResp.ProjectID

	c, b = doCmpHTTP(t, baseURL, token, http.MethodPatch, "/api/projects/"+projID, "application/json", []byte(`{"label":"cmp-relocated","path":"`+proj2+`","role_policy":{"manager":{"keep_warm_after_min":30}}}`))
	if c != http.StatusOK {
		t.Fatalf("%s PATCH /api/projects = %d %s", label, c, b)
	}

	c, b = doCmpHTTP(t, baseURL, token, http.MethodPost, "/api/projects/"+projID+"/bots", "application/json", []byte(`{"name":"cmp-bot","kind":"claude"}`))
	if c != http.StatusOK && c != http.StatusCreated {
		t.Fatalf("%s POST /bots = %d %s", label, c, b)
	}
	var botResp struct {
		ID    string `json:"id"`
		BotID string `json:"bot_id"`
	}
	if err := json.Unmarshal(b, &botResp); err != nil {
		t.Fatalf("%s bot decode %s: %v", label, b, err)
	}
	botID := botResp.ID
	if botID == "" {
		botID = botResp.BotID
	}
	if botID == "" {
		t.Fatalf("%s missing bot id: %s", label, b)
	}

	if c, b = doCmpHTTP(t, baseURL, token, http.MethodPatch, "/api/bots/"+botID, "application/json", []byte(`{"name":"cmp-bot-2","model":"sonnet","runtime_override":{"keep_warm_after_min":30}}`)); c != http.StatusOK {
		t.Fatalf("%s PATCH /bots = %d %s", label, c, b)
	}
	if c, b = doCmpHTTP(t, baseURL, token, http.MethodPut, "/api/bots/"+botID+"/role", "application/json", []byte(`{"role":"manager"}`)); c != http.StatusOK {
		t.Fatalf("%s PUT /role = %d %s", label, c, b)
	}
	if c, b = doCmpHTTP(t, baseURL, token, http.MethodPatch, "/api/projects/"+projID, "application/json", []byte(`{"mode":"expert","manager_bot_id":"`+botID+`"}`)); c != http.StatusOK {
		t.Fatalf("%s PATCH /projects expert = %d %s", label, c, b)
	}
	c, b = doCmpHTTP(t, baseURL, token, http.MethodPost, "/api/projects/"+projID+"/members", "application/json", []byte(`{"name":"cmp-sec","kind":"claude","role":"executor"}`))
	if c != http.StatusOK && c != http.StatusCreated {
		t.Fatalf("%s POST /members = %d %s", label, c, b)
	}
	var memResp struct {
		ID    string `json:"id"`
		BotID string `json:"bot_id"`
	}
	_ = json.Unmarshal(b, &memResp)
	memID := memResp.ID
	if memID == "" {
		memID = memResp.BotID
	}
	if c, b = doCmpHTTP(t, baseURL, token, http.MethodDelete, "/api/bots/"+memID+"?mode=soft", "", nil); c != http.StatusOK {
		t.Fatalf("%s DELETE soft = %d %s", label, c, b)
	}
	if c, b = doCmpHTTP(t, baseURL, token, http.MethodPost, "/api/bots/"+memID+"/restore", "application/json", []byte(`{}`)); c != http.StatusOK {
		t.Fatalf("%s POST restore = %d %s", label, c, b)
	}
	if c, b = doCmpHTTP(t, baseURL, token, http.MethodDelete, "/api/bots/"+memID, "", nil); c != http.StatusOK {
		t.Fatalf("%s DELETE hard = %d %s", label, c, b)
	}

	c, b = doCmpHTTP(t, baseURL, token, http.MethodPost, "/api/bots/"+botID+"/attachments?filename=cmp.txt", "text/plain", []byte("cmp-att"))
	if c != http.StatusOK {
		t.Fatalf("%s POST /attachments = %d %s", label, c, b)
	}
	var attResp struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(b, &attResp); err != nil {
		t.Fatalf("%s attachment decode %s: %v", label, b, err)
	}
	if raw, err := os.ReadFile(attResp.Path); err != nil || string(raw) != "cmp-att" {
		t.Fatalf("%s attachment file %q = %q, %v", label, attResp.Path, raw, err)
	}
	gi := filepath.Join(proj2, ".agents-manager", "attachments", ".gitignore")
	if err := os.WriteFile(gi, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, b = doCmpHTTP(t, baseURL, token, http.MethodPost, "/api/bots/"+botID+"/attachments?filename=cmp2.txt", "text/plain", []byte("cmp-att-2")); c != http.StatusOK {
		t.Fatalf("%s second /attachments = %d %s", label, c, b)
	}
	if raw, err := os.ReadFile(gi); err != nil || string(raw) != "keep\n" {
		t.Fatalf("%s overwrote .gitignore: %q, %v", label, raw, err)
	}

	if c, b = doCmpHTTP(t, baseURL, token, http.MethodGet, "/api/bots/"+botID+"/preview", "", nil); c != http.StatusOK || !strings.Contains(string(b), `"status":"off"`) {
		t.Fatalf("%s GET /preview = %d %s", label, c, b)
	}
	if c, b = doCmpHTTP(t, baseURL, token, http.MethodPost, "/api/bots/"+botID+"/preview", "application/json", []byte(`{"mode":"bogus"}`)); c != http.StatusBadRequest {
		t.Fatalf("%s POST /preview bogus = %d %s, want 400", label, c, b)
	}
	if c, b = doCmpHTTP(t, baseURL, token, http.MethodDelete, "/api/bots/"+botID+"/preview", "", nil); c != http.StatusOK {
		t.Fatalf("%s DELETE /preview = %d %s", label, c, b)
	}

	outDir := filepath.Join(dataDir, "outbox", botID)
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "r.txt"), []byte("cmp-out"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(outDir, "esc.txt")); err != nil {
		t.Fatal(err)
	}
	if c, b = doCmpHTTP(t, baseURL, token, http.MethodGet, "/api/bots/"+botID+"/outbox", "", nil); c != http.StatusOK || !strings.Contains(string(b), `"r.txt"`) {
		t.Fatalf("%s GET /outbox = %d %s", label, c, b)
	}
	if c, b = doCmpHTTP(t, baseURL, token, http.MethodGet, "/api/bots/"+botID+"/outbox/file?path=r.txt", "", nil); c != http.StatusOK || string(b) != "cmp-out" {
		t.Fatalf("%s GET /outbox/file = %d %s", label, c, b)
	}
	if c, _ = doCmpHTTP(t, baseURL, token, http.MethodGet, "/api/bots/"+botID+"/outbox/file?path=esc.txt", "", nil); c == http.StatusOK {
		t.Fatalf("%s outbox symlink leaked", label)
	}
	_, _ = doCmpHTTP(t, baseURL, token, http.MethodDelete, "/api/bots/"+botID+"/outbox/file?path=esc.txt", "", nil)
	if raw, err := os.ReadFile(outside); err != nil || string(raw) != "secret" {
		t.Fatalf("%s outbox DELETE followed symlink: %q %v", label, raw, err)
	}
	if c, b = doCmpHTTP(t, baseURL, token, http.MethodDelete, "/api/bots/"+botID+"/outbox/file?path=r.txt", "", nil); c != http.StatusNoContent {
		t.Fatalf("%s DELETE /outbox/file = %d %s", label, c, b)
	}
	if c, _ = doCmpHTTP(t, baseURL, token, http.MethodGet, "/api/bots/"+botID+"/scratchpad", "", nil); c != http.StatusNotFound {
		t.Fatalf("%s GET /scratchpad = %d, want 404", label, c)
	}

	if c, b = doCmpHTTP(t, baseURL, token, http.MethodDelete, "/api/projects/"+projID, "", nil); c != http.StatusOK {
		t.Fatalf("%s DELETE /api/projects = %d %s", label, c, b)
	}
	if _, err := os.Stat(proj2); err != nil {
		t.Fatalf("%s deleted user project dir: %v", label, err)
	}

	finalCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(finalCfg), "# cmp-keep-comment") {
		t.Fatalf("%s lost config comment:\n%s", label, finalCfg)
	}
}

func TestLiveProjectsMatchRustBehaviorOn3060(t *testing.T) {
	rustBin := strings.TrimSpace(os.Getenv("AM_RUST_CMP_BIN"))
	if rustBin == "" {
		t.Skip("AM_RUST_CMP_BIN not set")
	}

	rust := startRustCmpTarget(t, rustBin)
	syncSeededRustConfig(t, rust)
	runCmpSuite(t, "rust", rust.BaseURL, rust.UIToken, rust.DataDir, rust.CfgPath)

	c := liveProjectsCore(t, "# cmp-keep-comment\n[server]\nlisten = '127.0.0.1:9'\n")
	if cfg, err := c.hosts.cfg.Get(); err == nil {
		c.hosts.auth.Apply(hostwire.HostCfgs(cfg.Hosts))
	}
	deps.Configure(deps.Deps{
		DB:         c.conn,
		DataDir:    c.shadowRoot,
		UIToken:    auth.Fixed("go-cmp-tok"),
		Standalone: true,
		Upstream:   http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
	})
	t.Cleanup(deps.Reset)
	srv := httptest.NewServer(routes.Handler(http.NotFoundHandler()))
	defer srv.Close()

	runCmpSuite(t, "go", srv.URL, "go-cmp-tok", c.shadowRoot, filepath.Join(c.opts.dataDir, "config.toml"))
}
