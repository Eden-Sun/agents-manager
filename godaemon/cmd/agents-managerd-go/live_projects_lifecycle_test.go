//go:build unix

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/attachsweep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/promote"
)

type livePromoteDeps struct {
	promote.Deps
	c *core
}

func (d *livePromoteDeps) StartResume(ctx context.Context, botID string) (string, error) {
	if _, err := d.c.conn.ExecContext(ctx, "INSERT INTO runs(id,bot_id,state,started_at) VALUES('run-prom',?,'running',datetime('now'))", botID); err != nil {
		return "", err
	}
	return "run-prom", nil
}

func TestLiveProjectsBotsMembersRolePromoteOutboxAndCleanup(t *testing.T) {
	claudeCfg := t.TempDir()
	seed := "# keep-top-comment\n[server]\nlisten = '127.0.0.1:9' # keep-inline\n\n[[identities]]\nname = \"cc1\"\nkind = \"claude\"\n[identities.env]\nCLAUDE_CONFIG_DIR = \"" + claudeCfg + "\"\n"
	c := liveProjectsCore(t, seed)
	if cfg, err := c.hosts.cfg.Get(); err == nil {
		c.hosts.auth.Apply(hostwire.HostCfgs(cfg.Hosts))
	}
	deps.Configure(deps.Deps{
		DB:         c.conn,
		DataDir:    c.dataRoot(),
		UIToken:    auth.Fixed("live-tok"),
		Standalone: true,
		Upstream:   http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
	})
	t.Cleanup(deps.Reset)
	h := routes.Handler(http.NotFoundHandler())

	do := func(method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1"+target, strings.NewReader(body))
		req.Header.Set("X-AM-Token", "live-tok")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	projDir1 := t.TempDir()
	projDir2 := t.TempDir()
	wProj := do(http.MethodPost, "/api/projects", `{"path":"`+projDir1+`","label":"alpha","host":"local"}`)
	if wProj.Code != http.StatusOK && wProj.Code != http.StatusCreated {
		t.Fatalf("POST /api/projects = %d %s", wProj.Code, wProj.Body)
	}
	var projResp struct {
		ID string `json:"project_id"`
	}
	if err := json.Unmarshal(wProj.Body.Bytes(), &projResp); err != nil || projResp.ID == "" {
		t.Fatalf("project id decode from %s: %v", wProj.Body, err)
	}
	projID := projResp.ID

	wPatchProj := do(http.MethodPatch, "/api/projects/"+projID, `{"label":"beta","path":"`+projDir2+`","role_policy":{"manager":{"keep_warm_after_min":30}}}`)
	if wPatchProj.Code != http.StatusOK {
		t.Fatalf("PATCH /api/projects = %d %s", wPatchProj.Code, wPatchProj.Body)
	}

	wBot := do(http.MethodPost, "/api/projects/"+projID+"/bots", `{"name":"worker","kind":"claude"}`)
	if wBot.Code != http.StatusOK && wBot.Code != http.StatusCreated {
		t.Fatalf("POST /bots = %d %s", wBot.Code, wBot.Body)
	}
	var botResp struct {
		ID    string `json:"id"`
		BotID string `json:"bot_id"`
	}
	if err := json.Unmarshal(wBot.Body.Bytes(), &botResp); err != nil || (botResp.ID == "" && botResp.BotID == "") {
		t.Fatalf("bot id decode from %s: %v", wBot.Body, err)
	}
	botID := botResp.ID
	if botID == "" {
		botID = botResp.BotID
	}

	if w := do(http.MethodPatch, "/api/bots/"+botID, `{"name":"worker-2","model":"sonnet","runtime_override":{"keep_warm_after_min":30}}`); w.Code != http.StatusOK {
		t.Fatalf("PATCH /bots = %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPut, "/api/bots/"+botID+"/role", `{"role":"manager"}`); w.Code != http.StatusOK {
		t.Fatalf("PUT /role = %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPatch, "/api/projects/"+projID, `{"mode":"expert","manager_bot_id":"`+botID+`"}`); w.Code != http.StatusOK {
		t.Fatalf("PATCH /api/projects expert = %d %s", w.Code, w.Body)
	}

	wHire := do(http.MethodPost, "/api/projects/"+projID+"/members", `{"name":"sec","kind":"claude","role":"executor"}`)
	if wHire.Code != http.StatusOK && wHire.Code != http.StatusCreated {
		t.Fatalf("POST /members = %d %s", wHire.Code, wHire.Body)
	}
	var memResp struct {
		ID    string `json:"id"`
		BotID string `json:"bot_id"`
	}
	if err := json.Unmarshal(wHire.Body.Bytes(), &memResp); err != nil || (memResp.ID == "" && memResp.BotID == "") {
		t.Fatalf("member id decode from %s: %v", wHire.Body, err)
	}
	memID := memResp.ID
	if memID == "" {
		memID = memResp.BotID
	}
	adoptChildID := "b-adopt-kid"
	wireExec(t, c, "INSERT INTO bots (id, project_id, parent_bot_id, managed_by, name, kind, cwd, hook_token, created_at) VALUES (?,?,?,'child',?,?,?,?,?)",
		adoptChildID, projID, botID, "adopt-kid", "claude", projDir2, "tok-adopt", "t")
	if w := do(http.MethodPost, "/api/bots/"+adoptChildID+"/member", `{"role":"specialist","track":"ops"}`); w.Code != http.StatusOK {
		t.Fatalf("POST /member = %d %s", w.Code, w.Body)
	}

	rawCfg, err := os.ReadFile(filepath.Join(c.opts.dataDir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# keep-top-comment", "# keep-inline", projDir2, "keep_warm_after_min", "sec"} {
		if !strings.Contains(string(rawCfg), want) {
			t.Fatalf("config.toml missing %q:\n%s", want, rawCfg)
		}
	}

	sid := "11111111-1111-4111-8111-111111111111"
	slug := strings.ReplaceAll(projDir2, "/", "-")
	transcript := filepath.Join(claudeCfg, "projects", slug, sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("{\"type\":\"user\",\"message\":\"hi\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	childID := "b-child-live"
	wireExec(t, c, "INSERT INTO bots (id, project_id, parent_bot_id, managed_by, name, kind, cwd, hook_token, identity, created_at) VALUES (?,?,?,'child',?,?,?,?,?,?)",
		childID, projID, botID, "kid", "claude", projDir2, "tok-kid", "cc1", "t")
	wireExec(t, c, "INSERT INTO runs (id, bot_id, state, started_at, native_session_id, transcript_path) VALUES ('run-kid',?,'exited','2026-01-01T00:00:00Z',?,?)",
		childID, sid, transcript)
	c.hostSvc.promoter.D = &livePromoteDeps{Deps: c.hostSvc.promoter.D, c: c}
	wProm := do(http.MethodPost, "/api/bots/"+childID+"/promote", `{"name":"kid-promoted"}`)
	if wProm.Code != http.StatusOK {
		t.Fatalf("POST /promote = %d %s", wProm.Code, wProm.Body)
	}
	var promResp struct {
		BotID string `json:"bot_id"`
		ID    string `json:"id"`
	}
	if err := json.Unmarshal(wProm.Body.Bytes(), &promResp); err != nil {
		t.Fatalf("promote decode %s: %v", wProm.Body, err)
	}
	promotedID := promResp.BotID
	if promotedID == "" {
		promotedID = promResp.ID
	}
	if promotedID == "" {
		t.Fatalf("promote response missing bot id: %s", wProm.Body)
	}
	var parentAfter *string
	if err := c.conn.QueryRow("SELECT parent_bot_id FROM bots WHERE id = ?", promotedID).Scan(&parentAfter); err != nil || parentAfter != nil {
		t.Fatalf("promoted bot parent=%v err=%v", parentAfter, err)
	}

	if wDel := do(http.MethodDelete, "/api/bots/"+memID+"?mode=soft", ""); wDel.Code != http.StatusOK {
		t.Fatalf("DELETE soft bot = %d %s", wDel.Code, wDel.Body)
	}
	if wRest := do(http.MethodPost, "/api/bots/"+memID+"/restore", `{}`); wRest.Code != http.StatusOK {
		t.Fatalf("POST restore bot = %d %s", wRest.Code, wRest.Body)
	}
	if wHard := do(http.MethodDelete, "/api/bots/"+memID, ""); wHard.Code != http.StatusOK {
		t.Fatalf("DELETE hard bot = %d %s", wHard.Code, wHard.Body)
	}

	outboxDir := filepath.Join(c.dataRoot(), "outbox", botID)
	if err := os.MkdirAll(outboxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outboxDir, "report.txt"), []byte("report-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideSecret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("DO-NOT-READ-OR-DELETE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSecret, filepath.Join(outboxDir, "escape.txt")); err != nil {
		t.Fatal(err)
	}

	wList := do(http.MethodGet, "/api/bots/"+botID+"/outbox", "")
	if wList.Code != http.StatusOK || !strings.Contains(wList.Body.String(), `"report.txt"`) {
		t.Fatalf("GET outbox = %d %s", wList.Code, wList.Body)
	}
	wGetFile := do(http.MethodGet, "/api/bots/"+botID+"/outbox/file?path=report.txt", "")
	if wGetFile.Code != http.StatusOK || wGetFile.Body.String() != "report-bytes" {
		t.Fatalf("GET outbox file = %d %s", wGetFile.Code, wGetFile.Body)
	}
	wGetSym := do(http.MethodGet, "/api/bots/"+botID+"/outbox/file?path=escape.txt", "")
	if wGetSym.Code == http.StatusOK || strings.Contains(wGetSym.Body.String(), "DO-NOT-READ") {
		t.Fatalf("outbox symlink must not leak secret: %d %s", wGetSym.Code, wGetSym.Body)
	}
	_ = do(http.MethodDelete, "/api/bots/"+botID+"/outbox/file?path=escape.txt", "")
	if got, err := os.ReadFile(outsideSecret); err != nil || string(got) != "DO-NOT-READ-OR-DELETE" {
		t.Fatalf("outbox DELETE followed symlink to outside secret: %q err=%v", got, err)
	}
	if wDelFile := do(http.MethodDelete, "/api/bots/"+botID+"/outbox/file?path=report.txt", ""); wDelFile.Code != http.StatusNoContent {
		t.Fatalf("DELETE outbox report.txt = %d %s", wDelFile.Code, wDelFile.Body)
	}
	if wScratch := do(http.MethodGet, "/api/bots/"+botID+"/scratchpad", ""); wScratch.Code != http.StatusNotFound {
		t.Fatalf("GET scratchpad = %d, want 404", wScratch.Code)
	}

	orphanDir := filepath.Join(c.dataRoot(), "bots", "orphan-1")
	if err := os.MkdirAll(orphanDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphanDir, "x.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !c.api.runtime.Lifecycle.PurgeBotDir(context.Background(), "orphan-1", "local") {
		t.Fatal("PurgeBotDir(orphan-1) returned false")
	}
	if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
		t.Fatalf("orphanDir not removed: %v", err)
	}
	symBot := filepath.Join(c.dataRoot(), "bots", "orphan-sym")
	if err := os.Symlink(filepath.Dir(outsideSecret), symBot); err != nil {
		t.Fatal(err)
	}
	_ = c.api.runtime.Lifecycle.PurgeBotDir(context.Background(), "orphan-sym", "local")
	if _, err := os.Stat(outsideSecret); err != nil {
		t.Fatalf("PurgeBotDir followed symlinked bot dir: %v", err)
	}

	staleAtt := filepath.Join(projDir2, ".agents-manager", "attachments", "01M9TEST-stale.txt")
	if err := os.MkdirAll(filepath.Dir(staleAtt), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleAtt, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	wireExec(t, c, "INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, state, created_at) VALUES (?,?,?,?,?,?,?,?,?,?)",
		"att-stale", botID, "stale.txt", "text/plain", 5, staleAtt, staleAtt, "local", "failed", "t")
	attachsweep.ReconcileOrphans(context.Background(), c.lcRun.run.Base.AttachDeps())
	if _, err := os.Stat(staleAtt); !os.IsNotExist(err) {
		t.Fatalf("failed attachment not swept in ModeLive: %v", err)
	}

	if wBusy := do(http.MethodDelete, "/api/projects/"+projID, ""); wBusy.Code != http.StatusConflict {
		t.Fatalf("DELETE /api/projects with running bot = %d %s, want 409", wBusy.Code, wBusy.Body)
	}
	wireExec(t, c, "UPDATE runs SET state = 'exited' WHERE id = 'run-prom'")
	if wDelProj := do(http.MethodDelete, "/api/projects/"+projID, ""); wDelProj.Code != http.StatusOK {
		t.Fatalf("DELETE /api/projects = %d %s", wDelProj.Code, wDelProj.Body)
	}
	if _, err := os.Stat(projDir2); err != nil {
		t.Fatalf("DELETE /api/projects must never delete user project directory: %v", err)
	}
}
