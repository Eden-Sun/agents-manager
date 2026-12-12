package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func hookString(s string) *string { return &s }

func hookSnapshot(t *testing.T, c *core) (string, []string) {
	t.Helper()
	b, err := os.ReadFile(c.hosts.cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := c.conn.Query("SELECT name FROM sqlite_schema WHERE type = 'table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	var data []string
	for _, name := range names {
		rows, err := c.conn.Query(`SELECT * FROM "` + strings.ReplaceAll(name, `"`, `""`) + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, "table:"+name)
		for rows.Next() {
			values := make([]any, len(cols))
			dest := make([]any, len(cols))
			for i := range values {
				dest[i] = &values[i]
			}
			if err := rows.Scan(dest...); err != nil {
				t.Fatal(err)
			}
			data = append(data, fmt.Sprintf("%s:%#v", name, values))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(data)
	return string(b), data
}

func TestShadowConfigValidationBeforeAnyWrite(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*config.Config)
	}{
		{"same project id", func(c *config.Config) {
			c.Projects[0].Bots = append(c.Projects[0].Bots, config.BotCfg{ID: hookString("b1"), Name: "other", Kind: "claude"})
		}},
		{"cross project id", func(c *config.Config) {
			c.Projects[1].Bots = append(c.Projects[1].Bots, config.BotCfg{ID: hookString("b1"), Name: "other", Kind: "claude"})
		}},
		{"same project name", func(c *config.Config) {
			c.Projects[0].Bots = append(c.Projects[0].Bots, config.BotCfg{ID: hookString("b2"), Name: "first", Kind: "claude"})
		}},
		{"reserved environment", func(c *config.Config) {
			c.Projects[0].Bots[0].Env = map[string]string{"AM_BOT_TOKEN": "fake-secret-value"}
		}},
		{"nul argument", func(c *config.Config) { c.Projects[0].Bots[0].Args = []string{"bad\x00argument"} }},
		{"invalid host", func(c *config.Config) {
			c.Hosts = append(c.Hosts, config.HostCfg{Name: "invalid host", SSH: "user@fake", SSHPort: 22, HerdrSession: "agents"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := shadowCore(t, func(o *options) {
				o.port = 17781
				seed := "[server]\nlisten = '127.0.0.1:17781'\n\n[[projects]]\nid = 'p1'\npath = '/tmp/hook-p1'\nlabel = 'p1'\nhost = 'local'\n\n[[projects.bots]]\nid = 'b1'\nname = 'first'\nkind = 'claude'\n\n[[projects]]\nid = 'p2'\npath = '/tmp/hook-p2'\nlabel = 'p2'\nhost = 'local'\n"
				if err := os.WriteFile(filepath.Join(o.dataDir, "config.toml"), []byte(seed), 0o600); err != nil {
					t.Fatal(err)
				}
			})
			ctx := context.Background()
			err := c.hosts.project.ProjectAtStartup(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			before, bots := hookSnapshot(t, c)
			err = c.hosts.project.UpdateAndProject(ctx, func(cfg *config.Config) error { tc.edit(cfg); return nil })
			var invalid *configcheck.Invalid
			if !errors.As(err, &invalid) {
				t.Errorf("error = %v, want config invalid", err)
			}
			after, gotBots := hookSnapshot(t, c)
			if after != before {
				t.Error("config bytes changed")
			}
			if !reflect.DeepEqual(gotBots, bots) {
				t.Errorf("bots changed: %v -> %v", bots, gotBots)
			}
		})
	}
}

func TestShadowConfigExistingInvalidEntryBlocksUnrelatedWrite(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.port = 17782 })
	ctx := context.Background()
	raw, err := os.ReadFile(c.hosts.cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, []byte("\n[[hosts]]\nname = 'bad host'\nssh = 'user@fake'\nherdr_session = 'agents'\n")...)
	if err := os.WriteFile(c.hosts.cfg.Path(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	before, bots := hookSnapshot(t, c)
	err = c.hosts.cfg.Update(ctx, func(cfg *config.Config) error { cfg.Server.Listen = "127.0.0.1:17782"; return nil })
	var invalid *configcheck.Invalid
	if !errors.As(err, &invalid) {
		t.Errorf("error = %v, want invalid", err)
	}
	after, got := hookSnapshot(t, c)
	if after != before || !reflect.DeepEqual(bots, got) {
		t.Fatal("failed update changed disk or bots")
	}
	if !strings.Contains(after, "bad host") {
		t.Fatal("the manually edited host disappeared")
	}
}

func TestShadowConfigUndoRestoresAnExistingInvalidEntry(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.port = 17783 })
	ctx := context.Background()
	raw, err := os.ReadFile(c.hosts.cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, []byte("\n[[hosts]]\nname = 'bad host'\nssh = 'user@fake'\nherdr_session = 'agents'\n")...)
	if err := os.WriteFile(c.hosts.cfg.Path(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	change, err := c.hosts.cfg.Change(ctx, func(cfg *config.Config) error { cfg.Hosts = nil; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := c.hosts.cfg.Undo(ctx, change); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(c.hosts.cfg.Path())
	if err != nil || !bytes.Equal(after, raw) {
		t.Fatalf("undo did not restore original bytes: %v", err)
	}
}

func TestShadowConfigAuditExcludesSecretValues(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	c := shadowCore(t, func(o *options) { o.port = 17784 })
	ctx := context.Background()
	path := c.hosts.cfg.Path()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, []byte("\n[[identities]]\nname = 'fakeid'\nkind = 'claude'\nenv = { EXAMPLE = 'FAKE_SECRET_EXTERNAL' }\n")...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		cfg.Identities[0].Env["EXAMPLE"] = "FAKE_SECRET_INTERNAL"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	text := logs.String()
	if !strings.Contains(text, "config.toml written") || !strings.Contains(text, "changed outside this daemon") {
		t.Fatalf("missing audit entries: %s", text)
	}
	if !strings.Contains(text, "caller=") || !strings.Contains(text, "noticed_by=") {
		t.Fatalf("missing audit callers: %s", text)
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "config.toml written") || strings.Contains(line, "changed outside this daemon") {
			if !strings.Contains(line, "wire_config_hooks_test.go:") {
				t.Fatalf("missing call site: %s", line)
			}
		}
	}
	if strings.Contains(text, "FAKE_SECRET_EXTERNAL") || strings.Contains(text, "FAKE_SECRET_INTERNAL") {
		t.Fatal("audit log contains a secret value")
	}
}

func TestShadowConfigInvalidHTTPResponse(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "cclass")
	c := shadowCore(t, func(o *options) { o.port = 17785 })
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.shadowRoot, UIToken: auth.Fixed("fake-user-token"), Standalone: true, Upstream: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })})
	t.Cleanup(deps.Reset)
	raw, err := os.ReadFile(c.hosts.cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, []byte("\n[[hosts]]\nname = 'bad host'\nssh = 'user@fake'\nherdr_session = 'agents'\n")...)
	if err := os.WriteFile(c.hosts.cfg.Path(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	before, dbBefore := hookSnapshot(t, c)
	req := httptest.NewRequest(http.MethodPut, "/api/settings/time-zone", strings.NewReader(`{"time_zone":"America/New_York"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AM-Token", "fake-user-token")
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"error":"config_invalid"`) || !strings.Contains(w.Body.String(), `"config_written":false`) {
		t.Errorf("response = %d %s", w.Code, w.Body)
	}
	after, dbAfter := hookSnapshot(t, c)
	if before != after || !reflect.DeepEqual(dbBefore, dbAfter) {
		t.Fatal("rejected HTTP write changed disk or DB")
	}
}

func TestShadowConfigAuditIdentifiesHTTPCallerWithoutToken(t *testing.T) {
	t.Setenv(deps.P2GroupsEnv, "cclass")
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	c := shadowCore(t, func(o *options) { o.port = 17787 })
	deps.Configure(deps.Deps{DB: c.conn, DataDir: c.shadowRoot, UIToken: auth.Fixed("fake-sensitive-token"), Standalone: true, Upstream: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })})
	t.Cleanup(deps.Reset)
	req := httptest.NewRequest(http.MethodPut, "/api/settings/time-zone", strings.NewReader(`{"time_zone":"America/New_York"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AM-Token", "fake-sensitive-token")
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("response = %d %s", w.Code, w.Body)
	}
	if !strings.Contains(logs.String(), "PUT /api/settings/time-zone") {
		t.Fatalf("missing caller in audit: %s", logs.String())
	}
	if strings.Contains(logs.String(), "fake-sensitive-token") {
		t.Fatal("audit exposed authentication token")
	}
}

func TestShadowConfigEditValidationGuardAndWriteOrder(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.port = 17786 })
	ctx := context.Background()
	before, dbBefore := hookSnapshot(t, c)
	editErr, guardErr := errors.New("edit refused"), errors.New("guard refused")
	guardCalled := false
	_, err := c.hosts.cfg.ChangeGuarded(ctx, func(*config.Config) error { return editErr }, func(config.Config) error { guardCalled = true; return nil })
	if !errors.Is(err, editErr) || guardCalled {
		t.Fatalf("edit error=%v guard=%v", err, guardCalled)
	}
	_, err = c.hosts.cfg.ChangeGuarded(ctx, func(cfg *config.Config) error {
		cfg.Hosts = append(cfg.Hosts, config.HostCfg{Name: "bad host", SSH: "fake", SSHPort: 22, HerdrSession: "agents"})
		return nil
	}, func(config.Config) error { guardCalled = true; return nil })
	var invalid *configcheck.Invalid
	if !errors.As(err, &invalid) || guardCalled {
		t.Fatalf("validation error=%v guard=%v", err, guardCalled)
	}
	_, err = c.hosts.cfg.ChangeGuarded(ctx, func(cfg *config.Config) error { cfg.Server.Listen = "127.0.0.1:17786"; return nil }, func(config.Config) error { guardCalled = true; return guardErr })
	if !errors.Is(err, guardErr) || !guardCalled {
		t.Fatalf("guard error=%v called=%v", err, guardCalled)
	}
	after, dbAfter := hookSnapshot(t, c)
	if before != after || !reflect.DeepEqual(dbBefore, dbAfter) {
		t.Fatal("rejected edit or guard changed disk or DB")
	}
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error { cfg.Server.Listen = "127.0.0.1:17786"; return nil }); err != nil {
		t.Fatal(err)
	}
	got, err := c.hosts.cfg.Get()
	if err != nil || got.Server.Listen != "127.0.0.1:17786" {
		t.Fatalf("config=%v error=%v", got.Server.Listen, err)
	}
	updated, dbAfter := hookSnapshot(t, c)
	if updated == before || !strings.Contains(updated, "127.0.0.1:17786") || !reflect.DeepEqual(dbBefore, dbAfter) {
		t.Fatal("valid update did not persist without changing the DB")
	}
}
