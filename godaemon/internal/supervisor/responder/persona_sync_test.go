package responder

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type personaConfig struct {
	cfg config.Config
}

func (p *personaConfig) UpdateAndProject(_ context.Context, edit func(*config.Config) error) error {
	return edit(&p.cfg)
}

func twoBotConfig(userText string) (*config.Config, config.BotCfg) {
	user := config.NewBot("fixer", "claude")
	user.ID = str("fixer")
	user.Persona = str(userText)
	user.Args = []string{"--verbose"}
	resp := config.NewBot("AGM-responder", "claude")
	resp.ID = str("resp")
	resp.Persona = str("old")
	resp.Args = []string{"--model", "x"}
	proj := config.NewProject("/tmp", "p")
	proj.ID = str("p")
	proj.Bots = []config.BotCfg{user, resp}
	return &config.Config{Projects: []config.ProjectCfg{proj}}, user
}

func TestSetPersonaInChangesOnlyTheNamedBot(t *testing.T) {
	userText := "使用者寫的人設\r\n  保留尾端空白  \n"
	cfg, userBefore := twoBotConfig(userText)
	resp := cfg.Projects[0].Bots[1]
	argsBefore := resp.Args

	if !SetPersonaIn(cfg, "resp", "new persona") {
		t.Fatal("the responder bot is in config")
	}
	if got := cfg.Projects[0].Bots[0]; !reflect.DeepEqual(got, userBefore) {
		t.Fatalf("the user's bot changed: %+v", got)
	}
	got := cfg.Projects[0].Bots[1]
	if got.Persona == nil || *got.Persona != "new persona" {
		t.Fatalf("persona = %v, want the new text", got.Persona)
	}
	if !reflect.DeepEqual(got.Args, argsBefore) || got.Name != "AGM-responder" {
		t.Fatalf("the rest of the named bot changed: args=%v name=%v", got.Args, got.Name)
	}
	if SetPersonaIn(cfg, "missing", "x") {
		t.Fatal("an unknown bot must report not found")
	}
}

func TestApplyPersonaWritesTheResponderConfigAndItsFileAndNothingElse(t *testing.T) {
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	cfg, userBefore := twoBotConfig("使用者寫的人設")
	pc := &personaConfig{cfg: *cfg}
	dataDir := t.TempDir()
	if err := os.MkdirAll(Dir(dataDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ApplyPersona(ctx, PersonaDeps{Store: s, FS: localfs.New(), Config: pc, DataDir: dataDir}, "new persona"); err != nil {
		t.Fatal(err)
	}
	if got := pc.cfg.Projects[0].Bots[0]; !reflect.DeepEqual(got, userBefore) {
		t.Fatalf("the user's bot changed: %+v", got)
	}
	if got := pc.cfg.Projects[0].Bots[1].Persona; got == nil || *got != "new persona" {
		t.Fatalf("responder persona in config = %v", got)
	}
	raw, err := os.ReadFile(filepath.Join(Dir(dataDir), "persona.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "new persona" {
		t.Fatalf("persona.md = %q, want the exact text", raw)
	}
}

func TestApplyPersonaWithoutAResponderWritesNothing(t *testing.T) {
	s, ctx := flowStore(t)
	pc := &personaConfig{cfg: config.Config{}}
	dataDir := t.TempDir()
	if err := ApplyPersona(ctx, PersonaDeps{Store: s, FS: localfs.New(), Config: pc, DataDir: dataDir}, "new persona"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(Dir(dataDir), "persona.md")); err == nil {
		t.Fatal("no responder is set up, so no persona file may be written")
	}
}

func TestSetPersonaRefusesAStaleVersionAndTheSameTextBumpsNothing(t *testing.T) {
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	v1, err := SetPersona(ctx, s, "first", nil)
	if err != nil {
		t.Fatal(err)
	}
	wrong := v1 + 5
	_, err = SetPersona(ctx, s, "second", &wrong)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "version_mismatch" {
		t.Fatalf("a stale write must be refused as version_mismatch: %v", err)
	}
	if row, _ := store.GetRole(ctx, s, store.RoleResponder); row.PersonaText == nil || *row.PersonaText != "first" {
		t.Fatalf("a refused write changed the persona: %v", row.PersonaText)
	}
	same, err := SetPersona(ctx, s, "first", &wrong)
	if err != nil || same != v1 {
		t.Fatalf("the same text must not bump the version: got %d %v, want %d", same, err, v1)
	}
}
