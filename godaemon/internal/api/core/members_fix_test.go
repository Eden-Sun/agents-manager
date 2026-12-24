package core

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestAHireFinishesItsLaterStepsAfterTheCallerLeaves(t *testing.T) {
	e := newHireEnv(t)
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	e.cfg.after["create"] = cancel
	out, err := e.callCtx(ctx, asBot("boss"), postMember, http.MethodPost, membersURL,
		`{"name":"late","kind":"codex","role":"specialist","track":"db","fork_from":"codex-src"}`)
	if err != nil {
		t.Fatalf("the later steps must finish without the caller: %v", err)
	}
	id, _ := out["bot_id"].(string)
	if id == "" {
		t.Fatalf("out = %v", out)
	}
	entry := e.entry(id)
	if entry == nil || strOr(entry.Role) != "specialist" || strOr(entry.Track) != "db" || strOr(entry.ForkFrom) != "codex-src" {
		t.Fatalf("entry = %+v, want role/track/fork_from all written", entry)
	}
}

func TestAnAdoptRetrySkipsTheAddWhenTheEntryIsAlreadyInTheConfig(t *testing.T) {
	e := newHireEnv(t)
	e.richKid()
	e.ddl("CREATE TRIGGER boom BEFORE UPDATE OF managed_by ON bots BEGIN SELECT RAISE(ABORT,'no detach'); END")
	e.cfg.fail["remove"] = errors.New("remove is gone")

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	if _, err := e.adopt(user, "kid", `{"role":"advisor"}`); err == nil {
		t.Fatal("the first adopt must fail at the detach")
	}
	if !strings.Contains(buf.String(), "kid") || !strings.Contains(buf.String(), "no detach") {
		t.Fatalf("the detach failure must be logged with the bot id:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "rolling back") || !strings.Contains(buf.String(), "remove is gone") {
		t.Fatalf("rollback failure must be logged: %s", buf.String())
	}
	if got := e.dump("SELECT managed_by FROM bots WHERE id='kid'"); got != "child\n" {
		t.Fatalf("still a child after the failed adopt: %q", got)
	}
	if e.entry("kid") == nil {
		t.Fatal("the config entry must have survived the failed rollback")
	}

	e.ddl("DROP TRIGGER boom")
	e.cfg.fail = map[string]error{}
	out, err := e.adopt(user, "kid", `{"role":"advisor"}`)
	if err != nil {
		t.Fatalf("the retry must finish the detach instead of refusing: %v", err)
	}
	if out["member"] != true {
		t.Fatalf("out = %v", out)
	}
	if got := e.dump("SELECT managed_by, role FROM bots WHERE id='kid'"); got != "user advisor\n" {
		t.Fatalf("row = %q", got)
	}
	if n := strings.Count(e.configText(), "p1/astra"); n != 1 {
		t.Fatalf("config must hold the kid exactly once in p1:\n%s", e.configText())
	}
}

func TestAnAdoptWhoseIDBelongsToAnotherProjectDoesNotSkipTheAdd(t *testing.T) {
	e := newHireEnv(t)
	e.richKid()
	kidID := "kid"
	err := e.cfg.store.Update(e.ctx, func(c *config.Config) error {
		for i := range c.Projects {
			if c.Projects[i].ID != nil && *c.Projects[i].ID == "p2" {
				c.Projects[i].Bots = append(c.Projects[i].Bots, config.BotCfg{ID: &kidID, Name: "kid", Kind: "claude"})
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	e.cfg.store.SetHooks(configcheck.Hooks{})
	before := *e.cfg.BotEntryJSON(e.ctx, "p2", "kid")
	_, err = e.adopt(user, "kid", `{"role":"advisor"}`)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "member_config_failed" {
		t.Errorf("error = %v, want member_config_failed", err)
	}
	if e.cfg.BotEntryJSON(e.ctx, "p1", "kid") != nil {
		t.Error("p1 must not gain a duplicate entry")
	}
	after := e.cfg.BotEntryJSON(e.ctx, "p2", "kid")
	if after == nil || *after != before {
		t.Fatalf("p2 entry changed: %v", after)
	}
	if got := e.dump("SELECT managed_by FROM bots WHERE id='kid'"); got != "child\n" {
		t.Fatalf("row = %q, want child", got)
	}
}

func TestAnExistingMemberEntrySurvivesAFailedDetach(t *testing.T) {
	e := newHireEnv(t)
	e.richKid()
	id, note := "kid", "user-kept-setting"
	if err := e.cfg.store.Update(e.ctx, func(c *config.Config) error {
		for i := range c.Projects {
			if c.Projects[i].ID != nil && *c.Projects[i].ID == "p1" {
				c.Projects[i].Bots = append(c.Projects[i].Bots, config.BotCfg{ID: &id, Name: "astra", Kind: "claude", Persona: &note})
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := e.configText()
	e.ddl("CREATE TRIGGER boom BEFORE UPDATE OF managed_by ON bots BEGIN SELECT RAISE(ABORT,'no detach'); END")
	if _, err := e.adopt(user, "kid", `{"role":"advisor"}`); err == nil {
		t.Fatal("detach must fail")
	}
	if got := e.configText(); got != before {
		t.Fatalf("existing config changed:\n%s\nwas:\n%s", got, before)
	}
	if e.entry("kid") == nil || strOr(e.entry("kid").Persona) != note {
		t.Fatal("existing user setting lost")
	}
}

func TestAnEditedNewEntrySurvivesFailedDetach(t *testing.T) {
	e := newHireEnv(t)
	e.richKid()
	e.cfg.after["add"] = func() {
		note := "user-edited-setting"
		if err := e.cfg.store.Update(e.ctx, func(c *config.Config) error {
			for i := range c.Projects {
				for j := range c.Projects[i].Bots {
					b := &c.Projects[i].Bots[j]
					if b.ID != nil && *b.ID == "kid" {
						b.Persona = &note
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	e.ddl("CREATE TRIGGER boom BEFORE UPDATE OF managed_by ON bots BEGIN SELECT RAISE(ABORT,'no detach'); END")
	_, err := e.adopt(user, "kid", `{"role":"advisor"}`)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || !strings.Contains(lc.Message, "no detach") {
		t.Fatalf("detach error = %v", err)
	}
	if got := e.dump("SELECT managed_by FROM bots WHERE id='kid'"); got != "child\n" {
		t.Fatalf("row = %q", got)
	}
	entry := e.entry("kid")
	if entry == nil || strOr(entry.Persona) != "user-edited-setting" {
		t.Fatalf("edited entry lost: %+v", entry)
	}
}

func TestAnEntryCreatedBeforeTheAddIsNotReplaced(t *testing.T) {
	e := newHireEnv(t)
	e.richKid()
	e.cfg.beforeTrackedAdd = func() {
		id, note := "kid", "user-created-setting"
		if err := e.cfg.store.Update(e.ctx, func(c *config.Config) error {
			for i := range c.Projects {
				if c.Projects[i].ID != nil && *c.Projects[i].ID == "p1" {
					c.Projects[i].Bots = append(c.Projects[i].Bots, config.BotCfg{ID: &id, Name: "astra", Kind: "claude", Persona: &note})
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := e.adopt(user, "kid", `{"role":"advisor"}`)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "member_config_failed" {
		t.Fatalf("error = %v", err)
	}
	entry := e.entry("kid")
	if entry == nil || strOr(entry.Persona) != "user-created-setting" {
		t.Fatalf("entry lost: %+v", entry)
	}
	if got := e.dump("SELECT managed_by FROM bots WHERE id='kid'"); got != "child\n" {
		t.Fatalf("row = %q", got)
	}
}

func TestAnAdoptWaitsForTheBotLockAndRefusesAChildDeletedMeanwhile(t *testing.T) {
	e := newHireEnv(t)
	e.richKid()
	held, err := e.rt.Locks.LockBot(e.ctx, "kid")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.adopt(user, "kid", `{"role":"advisor"}`)
		done <- err
	}()
	select {
	case err := <-done:
		held.Unlock()
		t.Fatalf("the adopt did not wait for the bot lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	e.exec("UPDATE bots SET deleted_at='2026-12-01T00:00:00.000Z' WHERE id='kid'")
	held.Unlock()
	if err := <-done; !strings.HasPrefix(saying(err), "404") {
		t.Fatalf("a child deleted while the adopt waited must be refused: %v", err)
	}
	if e.entry("kid") != nil {
		t.Fatal("a deleted child must not get a member entry")
	}
}
