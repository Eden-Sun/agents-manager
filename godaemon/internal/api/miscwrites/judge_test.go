package miscwrites

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const judgeKeyPath = "/judge/key"

type memConfig struct {
	cfg       config.Config
	updateErr error
}

func (m *memConfig) Get() (config.Config, error) { return m.cfg, nil }

func (m *memConfig) Update(_ context.Context, edit func(*config.Config) error) error {
	if m.updateErr != nil {
		return m.updateErr
	}
	c := m.cfg
	if err := edit(&c); err != nil {
		return err
	}
	m.cfg = c
	return nil
}

type fileKeys struct{ files ports.LocalFS }

func (k fileKeys) ReadKey(ctx context.Context, path string) (string, error) {
	b, err := k.files.ReadFile(ctx, path, 4096)
	if err != nil {
		return "", fmt.Errorf("read key: %w", err)
	}
	key := strings.TrimSpace(string(b))
	if key == "" {
		return "", errors.New("empty key")
	}
	return key, nil
}

type judgeRig struct {
	cfg   *memConfig
	files *portstest.FakeLocalFS
	js    *JudgeSettings
}

func newJudgeRig(t *testing.T) *judgeRig {
	t.Helper()
	log := portstest.NewCallLog()
	files := portstest.NewFakeLocalFS(log)
	cfg := &memConfig{cfg: config.Config{Judge: config.JudgeCfg{KeyFile: judgeKeyPath, Enabled: false, Projects: []string{"a"}}}}
	return &judgeRig{cfg: cfg, files: files, js: &JudgeSettings{Config: cfg, Keys: fileKeys{files: files}, Files: files}}
}

func (r *judgeRig) keyDirEntries(t *testing.T) []string {
	t.Helper()
	entries, err := r.files.ReadDir(context.Background(), "/judge")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestJudgeKeyIsStoredOwnerOnlyAndPublishedOnce(t *testing.T) {
	r := newJudgeRig(t)
	enabled := true
	if _, err := r.js.put(context.Background(), judgeSettingsBody{Enabled: &enabled, Token: ptr("sk-judge-1")}); err != nil {
		t.Fatal(err)
	}
	got, err := r.files.ReadFile(context.Background(), judgeKeyPath, 4096)
	if err != nil || string(got) != "sk-judge-1\n" {
		t.Fatalf("key file %q err=%v", got, err)
	}
	info, err := r.files.Stat(context.Background(), judgeKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != fs.FileMode(0o600) {
		t.Fatalf("key file mode %v; the key must be owner-only", info.Mode().Perm())
	}
	if names := r.keyDirEntries(t); len(names) != 1 || names[0] != "key" {
		t.Fatalf("the staged file must be renamed into place, leftovers: %v", names)
	}
}

func TestJudgeKeyWriteFailureKeepsTheOldKeyAndLeavesNoStagedFile(t *testing.T) {
	r := newJudgeRig(t)
	if err := r.files.MkdirAll(context.Background(), "/judge", 0o755); err != nil {
		t.Fatal(err)
	}
	r.files.Seed(judgeKeyPath, []byte("old-key\n"), 0o600)
	r.cfg.updateErr = errors.New("config write refused")
	enabled := true
	if _, err := r.js.put(context.Background(), judgeSettingsBody{Enabled: &enabled, Token: ptr("new-key")}); err == nil {
		t.Fatal("a failed settings write must be an error")
	}
	got, _ := r.files.ReadFile(context.Background(), judgeKeyPath, 4096)
	if string(got) != "old-key\n" {
		t.Fatalf("the old key must survive a failed settings write, got %q", got)
	}
	if names := r.keyDirEntries(t); len(names) != 1 || names[0] != "key" {
		t.Fatalf("the staged key must be discarded, leftovers: %v", names)
	}
}

func TestJudgePublishFailureRestoresTheSettingsItChanged(t *testing.T) {
	r := newJudgeRig(t)
	if err := r.files.MkdirAll(context.Background(), "/judge", 0o755); err != nil {
		t.Fatal(err)
	}
	r.files.Fail("rename", "", errors.New("disk full"))
	enabled := true
	_, err := r.js.put(context.Background(), judgeSettingsBody{Enabled: &enabled, Projects: &[]string{"b"}, Token: ptr("new-key")})
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || !strings.Contains(lc.Message, "key publish failed") {
		t.Fatalf("publish failure must be an upstream error, got %v", err)
	}
	if r.cfg.cfg.Judge.Enabled || len(r.cfg.cfg.Judge.Projects) != 1 || r.cfg.cfg.Judge.Projects[0] != "a" {
		t.Fatalf("settings must be restored after the key publish failed: %+v", r.cfg.cfg.Judge)
	}
	if strings.Contains(lc.Message, "new-key") {
		t.Fatal("the publish error must not carry the key")
	}
}

func TestJudgeKeyWithInnerSpacesIsRefusedBeforeAnyWrite(t *testing.T) {
	r := newJudgeRig(t)
	_, err := r.js.put(context.Background(), judgeSettingsBody{Token: ptr("two words")})
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcBad {
		t.Fatalf("a key with spaces must be a bad request, got %v", err)
	}
	if _, err := r.files.ReadFile(context.Background(), judgeKeyPath, 4096); err == nil {
		t.Fatal("a refused key must not create a key file")
	}
}

func TestJudgeEnablingWithoutAReadableKeyIsRefusedAndChangesNothing(t *testing.T) {
	r := newJudgeRig(t)
	enabled := true
	_, err := r.js.put(context.Background(), judgeSettingsBody{Enabled: &enabled})
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["error"] != "needs_key" {
		t.Fatalf("enabling without a key must be needs_key, got %v", err)
	}
	if r.cfg.cfg.Judge.Enabled {
		t.Fatal("judge must stay disabled when the key is missing")
	}
}

func captureDefaultLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestJudgeResponsesAndLogsNeverCarryTheKey(t *testing.T) {
	const secret = "SECRET-JUDGE-KEY-123"
	logs := captureDefaultLogs(t)
	logRequest := func(in judgeSettingsBody) {
		slog.Info("judge settings request", "body", in, "raw", fmt.Sprintf("%+v", in))
	}
	in := func() judgeSettingsBody { return judgeSettingsBody{Enabled: ptr(false), Token: ptr(secret)} }

	ok := newJudgeRig(t)
	out, err := ok.js.put(context.Background(), in())
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), secret) {
		t.Fatalf("the settings response must not carry the key: %s", body)
	}
	logRequest(in())

	settingsFail := newJudgeRig(t)
	settingsFail.cfg.updateErr = errors.New("config write refused")
	if _, err := settingsFail.js.put(context.Background(), in()); err == nil {
		t.Fatal("a failed settings write must be an error")
	}
	logRequest(in())

	publishFail := newJudgeRig(t)
	if err := publishFail.files.MkdirAll(context.Background(), "/judge", 0o755); err != nil {
		t.Fatal(err)
	}
	publishFail.files.Fail("rename", "", errors.New("disk full"))
	if _, err := publishFail.js.put(context.Background(), in()); err == nil {
		t.Fatal("a failed publish must be an error")
	}
	logRequest(in())

	if strings.Contains(logs.String(), secret) {
		t.Fatalf("logs must not carry the key: %s", logs.String())
	}
}

func TestJudgeWildcardProjectIsTheOnlyProjectAndRoundTrips(t *testing.T) {
	r := newJudgeRig(t)
	out, err := r.js.put(context.Background(), judgeSettingsBody{Projects: &[]string{" * ", "*", " "}})
	if err != nil {
		t.Fatal(err)
	}
	if got := out["projects"]; fmt.Sprint(got) != "[*]" {
		t.Fatalf("projects in the response: %v", got)
	}
	if got := r.cfg.cfg.Judge.Projects; len(got) != 1 || got[0] != "*" {
		t.Fatalf("projects in the config: %v", got)
	}
}

func ptr[T any](v T) *T { return &v }

func collisionRequest(t *testing.T, body string, headers map[string]string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/judge/collision-check", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func claimBody(title string) string {
	b, _ := json.Marshal(map[string]any{"issue": 1330, "title": title, "child": "newbie", "branch": "fix/newbie-g1330"})
	return string(b)
}

func TestCollisionCheckWithoutABotIdentityIsForbiddenAndQueuesNothing(t *testing.T) {
	scheduled := 0
	rt := &Runtime{Collision: &Collision{Schedule: func(context.Context, judge.ClaimAsk) { scheduled++ }}}
	_, err := postCollisionCheck(rt, collisionRequest(t, claimBody("修卡住的畫面判斷"), nil))
	lc := lcErr(t, err)
	if lc.Kind != ports.LcForbidden || lc.Body["reason"] != "bot_only" {
		t.Fatalf("no identity must be forbidden as bot_only, got kind=%s body=%v", lc.Kind, lc.Body)
	}
	if scheduled != 0 {
		t.Fatal("nothing may be queued without a proven bot")
	}
}

func TestCollisionCheckWithAForgedTokenIsRefusedAndQueuesNothing(t *testing.T) {
	store, _ := testdb.ShadowStore(t, collisionSeed)
	scheduled := 0
	rt := &Runtime{Collision: &Collision{Store: store, Schedule: func(context.Context, judge.ClaimAsk) { scheduled++ }}}
	_, err := postCollisionCheck(rt, collisionRequest(t, claimBody("修卡住的畫面判斷"), map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": "not-the-token"}))
	if err == nil {
		t.Fatal("a token that does not match the bot must be refused")
	}
	if scheduled != 0 {
		t.Fatal("nothing may be queued for a forged bot")
	}
}

func TestCollisionCheckFromAProvenBotIsAcceptedAndQueuedForItsProject(t *testing.T) {
	store, _ := testdb.ShadowStore(t, collisionSeed)
	var got []judge.ClaimAsk
	rt := &Runtime{Collision: &Collision{Store: store, Schedule: func(_ context.Context, ask judge.ClaimAsk) { got = append(got, ask) }}}
	resp, err := postCollisionCheck(rt, collisionRequest(t, claimBody("  修卡住的畫面判斷  "), map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": "tok-b1"}))
	if err != nil {
		t.Fatal(err)
	}
	if resp.status != http.StatusAccepted || resp.body.(map[string]any)["queued"] != true {
		t.Fatalf("a proven bot must get 202 queued, got %d %v", resp.status, resp.body)
	}
	if len(got) != 1 || got[0].Caller != "b1" || got[0].ProjectID != "p1" || got[0].Title != "修卡住的畫面判斷" {
		t.Fatalf("queued ask: %+v", got)
	}
}

func TestCollisionQueueRefusesBlankAndOverlongTitlesAndAcceptsTheLimit(t *testing.T) {
	store, _ := testdb.ShadowStore(t, collisionSeed)
	scheduled := 0
	c := &Collision{Store: store, Schedule: func(context.Context, judge.ClaimAsk) { scheduled++ }}
	var in collisionBody
	if err := json.Unmarshal([]byte(claimBody("   ")), &in); err != nil {
		t.Fatal(err)
	}
	if err := c.queue(context.Background(), "b1", in); lcErr(t, err).Kind != ports.LcBad {
		t.Fatalf("a blank title must be a bad request, got %v", err)
	}
	in.Title = strings.Repeat("字", 501)
	if err := c.queue(context.Background(), "b1", in); lcErr(t, err).Kind != ports.LcBad {
		t.Fatalf("a 501-character title must be a bad request, got %v", err)
	}
	if scheduled != 0 {
		t.Fatal("refused claims must not be scheduled")
	}
	in.Title = strings.Repeat("字", 500)
	if err := c.queue(context.Background(), "b1", in); err != nil {
		t.Fatalf("a 500-character title is within the limit: %v", err)
	}
	if scheduled != 1 {
		t.Fatalf("the accepted claim must be scheduled once, got %d", scheduled)
	}
}

func TestCollisionQueueForAVanishedBotIsNotFoundNamingTheBot(t *testing.T) {
	store, _ := testdb.ShadowStore(t, collisionSeed)
	c := &Collision{Store: store, Schedule: func(context.Context, judge.ClaimAsk) { t.Fatal("no ask for an unknown bot") }}
	var in collisionBody
	if err := json.Unmarshal([]byte(claimBody("修卡住的畫面判斷")), &in); err != nil {
		t.Fatal(err)
	}
	lc := lcErr(t, c.queue(context.Background(), "01MGHOSTBOT", in))
	if lc.Kind != ports.LcNotFoundValue || lc.Body["what"] != "bot" || !strings.Contains(fmt.Sprint(lc.Body["message"]), "01MGHOSTBOT") {
		t.Fatalf("a vanished bot must be not_found what=bot naming it: kind=%s body=%v", lc.Kind, lc.Body)
	}
}

const collisionSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','newbie','claude','tok-b1','t');
`
