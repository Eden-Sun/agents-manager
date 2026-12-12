package core

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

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

func TestAHireFailureAfterCreateNamesTheBotAndSaysNotToResend(t *testing.T) {
	e := newHireEnv(t)
	e.cfg.fail["patch"] = errors.New("disk is gone")
	_, err := e.hire(asBot("boss"), `{"name":"half","kind":"codex","role":"specialist","track":"db"}`)
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("err = %v", err)
	}
	var id string
	if qerr := e.conn.QueryRow("SELECT id FROM bots WHERE name='half' AND deleted_at IS NULL AND managed_by='user'").Scan(&id); qerr != nil {
		t.Fatal(qerr)
	}
	if lc.Body["bot_id"] != id {
		t.Fatalf("body bot_id = %v, want the created bot %s (body %v)", lc.Body["bot_id"], id, lc.Body)
	}
	if msg, _ := lc.Body["message"].(string); !strings.Contains(msg, "不要原樣重送") {
		t.Fatalf("message = %q, want it to say do not resend as-is", msg)
	}
}

func TestAForkWriteFailureNamesTheCreatedBot(t *testing.T) {
	e := newHireEnv(t)
	e.cfg.fail["fork"] = errors.New("fork write failed")
	_, err := e.hire(asBot("boss"), `{"name":"half-fork","kind":"codex","role":"specialist","track":"db","fork_from":"codex-src"}`)
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("err = %v", err)
	}
	var id string
	if err := e.conn.QueryRow("SELECT id FROM bots WHERE name='half-fork' AND deleted_at IS NULL AND managed_by='user'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	msg, _ := lc.Body["message"].(string)
	if lc.Body["bot_id"] != id || !strings.Contains(msg, "不要原樣重送") {
		t.Fatalf("body = %v, want created bot %s and no resend instruction", lc.Body, id)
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
