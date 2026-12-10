package config_test

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type botAudit struct {
	external []string
	writes   []string
}

func botCount(c config.Config) int {
	n := 0
	for _, p := range c.Projects {
		n += len(p.Bots)
	}
	return n
}

func (*botAudit) ValidateProjection(config.Config) error { return nil }

func (h *botAudit) AuditExternalChange(_ context.Context, _ string, old, next config.Config) {
	h.external = append(h.external, fmt.Sprintf("%d>%d", botCount(old), botCount(next)))
}

func (h *botAudit) AuditWrite(_ context.Context, _ string, old, next config.Config) {
	h.writes = append(h.writes, fmt.Sprintf("%d>%d %s>%s", botCount(old), botCount(next), old.Server.HerdrSession, next.Server.HerdrSession))
}

const extraBot = "\n[[projects.bots]]\nid = 'b2'\nname = 'hand'\nkind = 'claude'\n"

func TestUndoAfterAnExternalBotAddAuditsItOnceAndTheWriteWithoutIt(t *testing.T) {
	path := scratch(t, projectsText)
	s := openStore(t, path)
	h := &botAudit{}
	s.SetHooks(h)
	c, err := s.Change(context.Background(), setHerdr("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(mustRead(t, path), extraBot...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), c); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if strings.Join(h.external, ",") != "1>2" {
		t.Fatalf("the external bot add is audited exactly once by the undo: %v", h.external)
	}
	if strings.Join(h.writes, ",") != "1>1 agents-manager>shadow,2>2 shadow>agents-manager" {
		t.Fatalf("the undo write must not repeat the external change: %v", h.writes)
	}
	got, err := config.Parse(mustRead(t, path))
	if err != nil {
		t.Fatal(err)
	}
	if botCount(got) != 2 || got.Server.HerdrSession != config.DefaultConfig().Server.HerdrSession {
		t.Fatalf("file: %s", mustRead(t, path))
	}
	mem, err := s.Get()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(mem, got) {
		t.Fatalf("memory after undo must be the undone file:\n%+v\n%+v", mem, got)
	}
}

func TestUndoRestoreUpdatesTheMemoryConfig(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	before, err := s.Get()
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Change(context.Background(), setHerdr("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	mem, err := s.Get()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(mem, before) {
		t.Fatalf("memory=%+v want %+v", mem.Server, before.Server)
	}
}

func TestACommentOnlyExternalEditIsNotAuditedAsAChange(t *testing.T) {
	path := scratch(t, projectsText)
	s := openStore(t, path)
	h := &botAudit{}
	s.SetHooks(h)
	if err := os.WriteFile(path, append([]byte("# hand note\n"), mustRead(t, path)...), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := s.Change(context.Background(), setHerdr("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(mustRead(t, path), "# trailing note\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if len(h.external) != 0 {
		t.Fatalf("comment-only edits are not config changes: %v", h.external)
	}
	if text := string(mustRead(t, path)); !strings.Contains(text, "# hand note") || !strings.Contains(text, "# trailing note") {
		t.Fatalf("comments lost:\n%s", text)
	}
}

func TestUndoingAChangeThatWroteNothingReturnsAtOnce(t *testing.T) {
	path := scratch(t, seedText)
	s := openStore(t, path)
	h := &botAudit{}
	s.SetHooks(h)
	noop, err := s.Change(context.Background(), func(*config.Config) error { return nil })
	if err != nil || noop.Written != nil {
		t.Fatalf("noop: %+v err=%v", noop, err)
	}
	if err := os.WriteFile(path, []byte("not = [toml"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(context.Background(), noop); err != nil {
		t.Fatalf("an unwritten change undoes without touching the disk: %v", err)
	}
	if string(mustRead(t, path)) != "not = [toml" || len(h.external)+len(h.writes) != 0 {
		t.Fatalf("external=%v writes=%v", h.external, h.writes)
	}
}
