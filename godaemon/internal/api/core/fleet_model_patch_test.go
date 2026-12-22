package core

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestFleetOperatorChangesOnlyModelAndEffortOnItselfAndSharedBots(t *testing.T) {
	e := newCoreEnv(t)
	e.bot("op", "operator", "t-op")
	e.userBot("s1", "shared")
	e.exec("INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('s1','restricted','/tmp/s1',?)", db.Now())
	e.patch.real = &auth.Resolver{DB: e.conn, FleetOperators: func(context.Context) []string { return []string{"op"} }}
	for _, target := range []string{"op", "s1"} {
		if _, err := e.patchAs(asBot("op"), target, `{"model":"opus","effort":"high","fast":false}`); err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		for _, body := range []string{`{"name":"other"}`, `{"env":{}}`, `{"env_merge":{"X":"1"}}`, `{"args":[]}`, `{"persona":"x"}`,
			`{"identity":"cc1"}`, `{"role":"executor"}`, `{"autostart":true}`, `{"runtime_override":{"keep_warm":false}}`,
			`{"model":"opus","name":"other"}`} {
			_, err := e.patchAs(asBot("op"), target, body)
			wantLc(t, err, ports.LcForbidden, "user_only")
		}
	}
	if len(e.cfg.botPatches) != 2 {
		t.Fatalf("only the model patches are written: %+v", e.cfg.botPatches)
	}
}
