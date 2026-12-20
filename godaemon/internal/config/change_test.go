package config_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type recordHooks struct {
	validateErr error
	external    int
	writes      []string
}

func (h *recordHooks) ValidateProjection(config.Config) error { return h.validateErr }

func (h *recordHooks) AuditExternalChange(context.Context, string, config.Config, config.Config) {
	h.external++
}

func (h *recordHooks) AuditWrite(_ context.Context, path string, old, next config.Config) {
	h.writes = append(h.writes, path)
}

func TestChangeReportsBaseAndWrittenText(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	c, err := s.Change(context.Background(), setHerdr("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	if string(c.Base) != seedText || c.Written == nil || c.Next.Server.HerdrSession != "shadow" {
		t.Fatalf("change: %+v", c)
	}
	noop, err := s.Change(context.Background(), func(*config.Config) error { return nil })
	if err != nil || noop.Written != nil {
		t.Fatalf("noop: %+v err=%v", noop, err)
	}
}

func TestUndoRestoresTheFileByteIdentical(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	c, err := s.Change(context.Background(), setHerdr("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), c); err != nil {
		t.Fatalf("undo: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != seedText {
		t.Fatalf("got:\n%s\nwant:\n%s", raw, seedText)
	}
}

func TestUndoKeepsAConcurrentEditToAnotherOwnedKey(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	c, err := s.Change(context.Background(), setHerdr("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(mustRead(t, path)), "127.0.0.1:9", "127.0.0.1:10", 1)
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), c); err != nil {
		t.Fatalf("undo: %v", err)
	}
	got, err := config.Parse(mustRead(t, path))
	if err != nil {
		t.Fatal(err)
	}
	if got.Server.Listen != "127.0.0.1:10" {
		t.Fatalf("concurrent edit lost: listen=%q", got.Server.Listen)
	}
	if want := config.DefaultConfig().Server.HerdrSession; got.Server.HerdrSession != want {
		t.Fatalf("herdr_session=%q, want %q", got.Server.HerdrSession, want)
	}
	if !strings.Contains(string(mustRead(t, path)), "# mine") {
		t.Fatal("comment lost")
	}
}

func TestUndoRefusesWhenTheSameFieldWasEditedConcurrently(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	c, err := s.Change(context.Background(), setHerdr("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(mustRead(t, path)), `herdr_session = "shadow"`, `herdr_session = "other"`, 1)
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), c); err == nil || !strings.Contains(err.Error(), "server.herdr_session") {
		t.Fatalf("want conflict naming server.herdr_session, got %v", err)
	}
	if string(mustRead(t, path)) != edited {
		t.Fatal("file changed despite refusal")
	}
}

func TestValidateProjectionBlocksTheWrite(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	boom := errors.New("projection rejects")
	h := &recordHooks{validateErr: boom}
	s.SetHooks(h)
	if err := s.Update(context.Background(), setHerdr("shadow")); !errors.Is(err, boom) {
		t.Fatalf("want validation error, got %v", err)
	}
	if string(mustRead(t, path)) != seedText {
		t.Fatal("file written despite validation failure")
	}
	if len(h.writes) != 0 {
		t.Fatalf("audit write called: %v", h.writes)
	}
}

func TestHooksAuditExternalChangeAndWrite(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	h := &recordHooks{}
	s.SetHooks(h)
	if err := s.Update(context.Background(), setHerdr("shadow")); err != nil {
		t.Fatal(err)
	}
	if len(h.writes) != 1 || !samePathForTest(h.writes[0], path) {
		t.Fatalf("writes=%v", h.writes)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(mustRead(t, path)), "127.0.0.1:9", "127.0.0.1:11", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(context.Background(), func(*config.Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if h.external != 1 {
		t.Fatalf("external audits=%d, want 1", h.external)
	}
}

func samePathForTest(a, b string) bool {
	if ra, err := filepath.EvalSymlinks(a); err == nil {
		a = ra
	}
	if rb, err := filepath.EvalSymlinks(b); err == nil {
		b = rb
	}
	return strings.EqualFold(a, b)
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type orderHooks struct{ calls []string }

func (h *orderHooks) ValidateProjection(config.Config) error {
	h.calls = append(h.calls, "validate")
	return nil
}

func (h *orderHooks) AuditExternalChange(context.Context, string, config.Config, config.Config) {
	h.calls = append(h.calls, "external")
}

func (h *orderHooks) AuditWrite(context.Context, string, config.Config, config.Config) {
	h.calls = append(h.calls, "write")
}

func TestTheStoreCallsTheInjectedHooksInOrder(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	h := &orderHooks{}
	s.SetHooks(h)
	if err := s.Update(context.Background(), setHerdr("changed")); err != nil {
		t.Fatal(err)
	}
	if strings.Join(h.calls, ",") != "validate,write" {
		t.Fatalf("calls=%v", h.calls)
	}
}

func TestAGuardRunsAfterValidationAndBlocksTheWrite(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	h := &orderHooks{}
	s.SetHooks(h)
	refused := errors.New("bulk delete")
	_, err := s.ChangeGuarded(context.Background(), setHerdr("changed"), func(next config.Config) error {
		h.calls = append(h.calls, "guard:"+next.Server.HerdrSession)
		return refused
	})
	if !errors.Is(err, refused) {
		t.Fatalf("err=%v", err)
	}
	if strings.Join(h.calls, ",") != "validate,guard:changed" {
		t.Fatalf("calls=%v", h.calls)
	}
	if string(mustRead(t, path)) != seedText {
		t.Fatal("guard refusal still wrote the file")
	}
}

func TestUndoRestoreAuditsTheWrittenConfigAsOld(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	var got []string
	s.SetHooks(auditFunc(func(old, next config.Config) { got = append(got, old.Server.HerdrSession+">"+next.Server.HerdrSession) }))
	c, err := s.Change(context.Background(), setHerdr("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "agents-manager>shadow,shadow>agents-manager" {
		t.Fatalf("audits=%v", got)
	}
}

type auditFunc func(old, next config.Config)

func (auditFunc) ValidateProjection(config.Config) error                                    { return nil }
func (auditFunc) AuditExternalChange(context.Context, string, config.Config, config.Config) {}
func (f auditFunc) AuditWrite(_ context.Context, _ string, old, next config.Config) {
	f(old, next)
}

const projectsText = "[server]\nlisten = '127.0.0.1:9'\n\n[[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\nfuture = 1\n\n[[projects.bots]]\nid = 'b1'\nname = 'worker'\nkind = 'claude'\nmodel = 'opus'\n"

func TestAProjectsEditKeepsUnknownKeysAndUndoRestoresTheEditedText(t *testing.T) {
	path := scratch(t, projectsText)
	s := openStore(t, path)
	if err := s.Update(context.Background(), func(c *config.Config) error {
		c.Projects[0].Label = "renamed"
		return nil
	}); err != nil {
		t.Fatalf("projects edit: %v", err)
	}
	if got := string(mustRead(t, path)); !strings.Contains(got, "label = \"renamed\"") || !strings.Contains(got, "future = 1") || !strings.Contains(got, "model = 'opus'") {
		t.Fatalf("projects edit lost text:\n%s", got)
	}
	if err := os.WriteFile(path, []byte(projectsText), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := s.Change(context.Background(), setHerdr("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(c.Written), "model = 'opus'") || !strings.Contains(string(c.Written), "future = 1") {
		t.Fatalf("projects not preserved:\n%s", c.Written)
	}
	edited := strings.Replace(string(c.Written), "127.0.0.1:9", "127.0.0.1:10", 1)
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(projectsText, "listen = '127.0.0.1:9'\n", "listen = '127.0.0.1:10'\nherdr_session = \"agents-manager\"\n", 1)
	want = strings.Replace(want, "future = 1\n", "future = 1\nmode = \"parent_child\"\nhost = \"local\"\n", 1)
	want = strings.Replace(want, "model = 'opus'\n", "model = 'opus'\nmanager_use = true\nargs = []\nautostart = false\ninject_hooks = true\nauto_approve = true\n\n[build]\nmax_concurrent = 2\ncargo_jobs = 2\ntest_threads = 8\nlease_ttl_secs = 180\n\n[build.remote]\nenabled = false\nhost = \"\"\nuser = \"\"\nssh_port = 22\nremote_root = \".cache/agents-manager/remote-cargo\"\ncargo_jobs = 4\ntest_threads = 8\ntimeout_secs = 720\nshared_idle_hours = 3\nmax_shared_dirs = 12\nmax_shared_gb = 20\nmax_concurrent = 0\n", 1)
	if got := string(mustRead(t, path)); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}
