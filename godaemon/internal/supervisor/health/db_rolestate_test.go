package health

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func TestRoleStateIsUnknownWhenTheRoleRecordCannotBeRead(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, "resp-bot", "proj", "/tmp"); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, "UPDATE supervisor_roles SET desired_running='not-a-number' WHERE role='responder'")
	if got := ReadRoleState(ctx, s, store.RoleResponder, noFault); got.Kind != RoleUnknown {
		t.Fatalf("unreadable role record = %+v, want unknown", got)
	}
}

func TestRoleStateIsUnknownWhenTheBotLookupFails(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	seedBot(t, s, "resp-bot", "AGM-responder", 0)
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, "resp-bot", "proj", "/tmp"); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, "UPDATE bots SET autostart='not-a-number' WHERE id='resp-bot'")
	if got := ReadRoleState(ctx, s, store.RoleResponder, noFault); got.Kind != RoleUnknown {
		t.Fatalf("failed bot lookup = %+v, want unknown", got)
	}
}

func TestRoleStateIsUnknownWhenTheActiveRunLookupFails(t *testing.T) {
	ctx := context.Background()
	s := healthShadowStore(t)
	seedBot(t, s, "resp-bot", "AGM-responder", 0)
	seedRun(t, s, "run-resp", "resp-bot", "running", "idle", db.Now())
	if err := store.SetRoleEnv(ctx, s, store.RoleResponder, "resp-bot", "proj", "/tmp"); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, "UPDATE runs SET adopted='not-a-number' WHERE id='run-resp'")
	if got := ReadRoleState(ctx, s, store.RoleResponder, noFault); got.Kind != RoleUnknown {
		t.Fatalf("failed run lookup = %+v, want unknown", got)
	}
}
