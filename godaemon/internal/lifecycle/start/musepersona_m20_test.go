package start

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func TestAMusePersonaThatCannotBeStagedFailsClosed(t *testing.T) {
	e := newLaunchEnv(t, "")
	ctx := context.Background()
	project := db.Project{ID: "p", Host: "local"}
	shimDir := "/tmp/shims"
	shim := &shimDir
	stage := func(b db.Bot) StagedPersona {
		return StagePersona(ctx, e.f, e.world, e.world, b, project, shim, map[string]any{}, "x", nil, nil, nil)
	}
	bot := e.bot("x", muse.Kind)
	if got := stage(bot); got.Kind != PersonaStaged {
		t.Fatalf("stageable muse persona = %+v, want staged", got)
	}
	e.f.personaFail = true
	if got := stage(bot); got.Kind != PersonaFailed {
		t.Fatalf("unstageable muse persona = %+v, want PersonaFailed so the start refuses", got)
	}
}
