package config_test

import (
	"context"
	"errors"
	"os"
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

func (h *recordHooks) AuditExternalChange(string, config.Config, config.Config) { h.external++ }

func (h *recordHooks) AuditWrite(path string, old, next config.Config) {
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
	if len(h.writes) != 1 || h.writes[0] != path {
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

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
