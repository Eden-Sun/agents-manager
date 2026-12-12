package hostidentity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/identitysync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type h13Config struct{ cfg config.Config }

func (c *h13Config) Get() (config.Config, error) { return c.cfg, nil }

type h13BotRef struct{ id, host, identity string }

type h13Projection struct {
	cfg   *config.Config
	bots  *[]h13BotRef
	after func()
}

func (p *h13Projection) UpdateAndProject(_ context.Context, f func(cfg *config.Config) error) error {
	next := *p.cfg
	next.Identities = slices.Clone(p.cfg.Identities)
	if err := f(&next); err != nil {
		return err
	}
	for _, b := range *p.bots {
		if !slices.ContainsFunc(next.Identities, func(i config.IdentityCfg) bool {
			return i.Name == b.identity && (i.IsHostless() || i.HostOrLocal() == b.host)
		}) {
			return &configcheck.Invalid{Msg: fmt.Sprintf("bots[0] references unknown identity %q", b.identity)}
		}
	}
	*p.cfg = next
	if p.after != nil {
		p.after()
	}
	return nil
}

type h13Quotas struct {
	mu        sync.Mutex
	m         map[string]quota.Quota
	forgotten []string
}

func (q *h13Quotas) Get(key string) (quota.Quota, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	v, ok := q.m[key]
	return v, ok
}

func (q *h13Quotas) Forget(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.forgotten = append(q.forgotten, key)
	delete(q.m, key)
}

type h13Event struct {
	kind    string
	payload map[string]any
	ctxErr  error
}

type h13Hosts struct {
	*portstest.FakeHostAuthority
}

func (h13Hosts) Names() []string { return []string{"local", "m4p"} }

type h13Rig struct {
	rt     *Runtime
	cfg    *h13Config
	proj   *h13Projection
	bots   []h13BotRef
	quotas *h13Quotas
	tools  *tools.Cache
	models []string
	mu     sync.Mutex
	events []h13Event
}

func h13NewRig(t *testing.T, seed string, identities []config.IdentityCfg) *h13Rig {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	cfg := &h13Config{cfg: config.Config{Identities: slices.Clone(identities)}}
	rig := &h13Rig{cfg: cfg, quotas: &h13Quotas{m: map[string]quota.Quota{}}, tools: tools.NewCache()}
	rig.proj = &h13Projection{cfg: &cfg.cfg, bots: &rig.bots}
	hosts := h13Hosts{FakeHostAuthority: portstest.NewFakeHostAuthority(nil)}
	hosts.SetLive("local", 1)
	hosts.SetLive("m4p", 1)
	hosts.SetHome("local", t.TempDir())
	rig.rt = &Runtime{
		Store:      store,
		Config:     cfg,
		Projection: rig.proj,
		Hosts:      hosts,
		Exec:       portstest.NewFakeHostExecPort(nil),
		Tools:      rig.tools,
		Quotas:     rig.quotas,
		ForgetModels: func(name string) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.models = append(rig.models, name)
		},
		FleetOperators: func(context.Context) []string { return nil },
		Emit: func(ctx context.Context, kind string, payload map[string]any) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.events = append(rig.events, h13Event{kind: kind, payload: payload, ctxErr: ctx.Err()})
		},
		SpawnDetect: func(string) {},
		Sync:        &identitysync.Service{},
	}
	return rig
}

func (r *h13Rig) del(ctx context.Context, name, query string) (map[string]any, error) {
	req := httptest.NewRequest(http.MethodDelete, "/api/identities/"+name+query, nil)
	req.SetPathValue("name", name)
	return r.rt.deleteIdentity(ctx, req, auth.Principal{Kind: auth.User})
}

func h13Conflict(t *testing.T, err error) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		t.Fatalf("err = %v, want conflict", err)
	}
	return lc
}

func h13Key(host, kind, name string) string {
	return quota.QuotaKey(host, quota.QuotaBase(kind, &name))
}

const h13BotSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1', '/tmp/p1', 'P1', 'local', '2026-01-01T00:00:00Z'), ('p9', '/tmp/p9', 'P9', 'm4p', '2026-01-01T00:00:00Z');
INSERT INTO bots (id, project_id, name, kind, identity, hook_token, created_at) VALUES
  ('b1', 'p1', 'alpha', 'claude', 'cc1', 'tok-b1', '2026-01-01T00:00:00Z'),
  ('b9', 'p9', 'worker', 'codex', 'work', 'tok-b9', '2026-01-01T00:00:00Z');
`

func TestDeleteIdentityRefusedWhileBotUsesIt(t *testing.T) {
	rig := h13NewRig(t, h13BotSeed, []config.IdentityCfg{{Name: "cc1", Kind: "claude", Host: "local"}})
	_, err := rig.del(context.Background(), "cc1", "?host=local")
	lc := h13Conflict(t, err)
	if lc.Body["reason"] != "identity still used by bots" || lc.Body["bot_id"] != "b1" || lc.Body["host"] != "local" {
		t.Fatalf("body = %v", lc.Body)
	}
	if len(rig.cfg.cfg.Identities) != 1 {
		t.Fatalf("identities = %v, want untouched", rig.cfg.cfg.Identities)
	}
}

func TestDeleteHostlessIdentityRefusedWhileRemoteBotReliesOnIt(t *testing.T) {
	rig := h13NewRig(t, h13BotSeed, []config.IdentityCfg{{Name: "work", Kind: "codex"}})
	_, err := rig.del(context.Background(), "work", "")
	lc := h13Conflict(t, err)
	if lc.Body["reason"] != "identity still used by bots" || lc.Body["bot_id"] != "b9" || lc.Body["host"] != "m4p" {
		t.Fatalf("body = %v", lc.Body)
	}
	if len(rig.cfg.cfg.Identities) != 1 {
		t.Fatalf("identities = %v, want untouched", rig.cfg.cfg.Identities)
	}
	rig.cfg.cfg.Identities = append(rig.cfg.cfg.Identities, config.IdentityCfg{Name: "work", Kind: "codex", Host: "m4p"})
	if _, err := rig.del(context.Background(), "work", ""); err != nil {
		t.Fatalf("with own remote identity: %v", err)
	}
	left := rig.cfg.cfg.Identities
	if len(left) != 1 || left[0].Host != "m4p" {
		t.Fatalf("left = %v, want only the m4p one", left)
	}
}

func TestDeleteForgetsQuotaAndModels(t *testing.T) {
	rig := h13NewRig(t, "", []config.IdentityCfg{
		{Name: "cc1", Kind: "claude", Host: "local"},
		{Name: "other", Kind: "claude", Host: "local"},
	})
	rig.quotas.m[h13Key("local", "claude", "cc1")] = quota.Quota{Host: "local"}
	rig.quotas.m[h13Key("local", "claude", "other")] = quota.Quota{Host: "local"}
	if _, err := rig.del(context.Background(), "cc1", "?host=local"); err != nil {
		t.Fatal(err)
	}
	if _, ok := rig.quotas.Get(h13Key("local", "claude", "cc1")); ok {
		t.Fatal("deleted identity quota reading kept")
	}
	if _, ok := rig.quotas.Get(h13Key("local", "claude", "other")); !ok {
		t.Fatal("other identity quota dropped")
	}
	if !slices.Equal(rig.models, []string{"cc1"}) {
		t.Fatalf("ForgetModels = %v", rig.models)
	}
	found := false
	for _, e := range rig.events {
		if e.kind == "quota_updated" && e.payload["quota"] == nil && e.payload["kind"] == h13Key("local", "claude", "cc1") {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %+v, want quota_updated nil for cc1", rig.events)
	}
}

func TestDeleteKeepsQuotaWhenShellAliasStillCarriesName(t *testing.T) {
	rig := h13NewRig(t, "", []config.IdentityCfg{{Name: "cc1", Kind: "claude", Host: "local"}})
	hosts := h13Hosts{FakeHostAuthority: portstest.NewFakeHostAuthority(nil)}
	hosts.SetLive("local", 1)
	fence, err := hosts.Fence(context.Background(), "local")
	if err != nil || fence == nil {
		t.Fatalf("fence: %v", err)
	}
	if !rig.tools.Publish(context.Background(), hosts.FakeHostAuthority, "local", tools.HostTools{
		Identities:      map[string]tools.IdentityInfo{},
		ShellIdentities: []tools.Identity{{Name: "cc1", Kind: "claude"}},
		CheckedAt:       "t",
	}, *fence) {
		t.Fatal("seed tools cache")
	}
	rig.quotas.m[h13Key("local", "claude", "cc1")] = quota.Quota{Host: "local"}
	if _, err := rig.del(context.Background(), "cc1", "?host=local"); err != nil {
		t.Fatal(err)
	}
	if _, ok := rig.quotas.Get(h13Key("local", "claude", "cc1")); !ok {
		t.Fatal("shell alias still carries the name; quota key must stay")
	}
}

func TestDeleteSeesBotCreatedAfterCheck(t *testing.T) {
	rig := h13NewRig(t, "", []config.IdentityCfg{{Name: "cc1", Kind: "claude", Host: "local"}})
	ctx, hooks := racepoint.With(context.Background())
	hooks.Arm(PointDeleteAfterCheck, "cc1", func(context.Context) {
		rig.bots = append(rig.bots, h13BotRef{id: "b-raced", host: "local", identity: "cc1"})
	})
	_, err := rig.del(ctx, "cc1", "?host=local")
	lc := h13Conflict(t, err)
	if lc.Body["reason"] != "identity still used by bots" || lc.Body["detail"] != "a bot started using it while it was being deleted" {
		t.Fatalf("body = %v", lc.Body)
	}
	if len(rig.cfg.cfg.Identities) != 1 {
		t.Fatalf("identities = %v, want the raced delete refused", rig.cfg.cfg.Identities)
	}
}

func TestDeleteEmitsEventAfterContextCanceled(t *testing.T) {
	rig := h13NewRig(t, "", []config.IdentityCfg{{Name: "cc1", Kind: "claude", Host: "local"}})
	ctx, cancel := context.WithCancel(context.Background())
	rig.proj.after = cancel
	if _, err := rig.del(ctx, "cc1", "?host=local"); err != nil {
		t.Fatal(err)
	}
	if len(rig.cfg.cfg.Identities) != 0 {
		t.Fatalf("identities = %v, want deleted", rig.cfg.cfg.Identities)
	}
	found := false
	for _, e := range rig.events {
		if e.kind == "identities_changed" {
			found = true
			if e.ctxErr != nil {
				t.Fatalf("emit ctx canceled: %v", e.ctxErr)
			}
		}
	}
	if !found {
		t.Fatalf("events = %+v, want identities_changed", rig.events)
	}
}
