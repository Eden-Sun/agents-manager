package hostidentity

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
)

type h13RealOwned struct{}

func (h13RealOwned) LoadOwned(context.Context) (projection.Owned, error) {
	return projection.NothingOwned{}, nil
}
func (h13RealOwned) OpsAlert(context.Context, string, string, string) {}

func TestARealProjectionRejectsDeletingAnIdentityTakenAfterTheCheck(t *testing.T) {
	rig := h13NewRig(t, "", nil)
	path := filepath.Join(t.TempDir(), "config.toml")
	raw := []byte("[[identities]]\nname = 'racer'\nkind = 'claude'\n\n[[projects]]\nid = 'p1'\npath = '/synthetic/project'\nlabel = 'test'\nhost = 'local'\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	cfg.SetHooks(configcheck.Hooks{})
	proj := &projection.Service{Config: cfg, Store: rig.rt.Store, Owned: h13RealOwned{}}
	if err := proj.ProjectAtStartup(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	rig.rt.Config, rig.rt.Projection = cfg, proj
	ctx, hooks := racepoint.With(context.Background())
	var afterBot []byte
	hooks.Arm(PointDeleteAfterCheck, "racer", func(ctx context.Context) {
		id, identity := "raced-bot", "racer"
		if err := proj.UpdateAndProject(ctx, func(c *config.Config) error {
			c.Projects[0].Bots = append(c.Projects[0].Bots, config.BotCfg{ID: &id, Name: "raced", Kind: "claude", Identity: &identity})
			return nil
		}); err != nil {
			t.Fatalf("create bot: %v", err)
		}
		var err error
		afterBot, err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	})
	_, err = rig.del(ctx, "racer", "")
	h13Conflict(t, err)
	afterDelete, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterBot, afterDelete) {
		t.Fatal("rejected identity delete changed the config")
	}
	got, err := cfg.Get()
	if err != nil || len(got.Identities) != 1 || got.Identities[0].Name != "racer" || len(got.Projects[0].Bots) != 1 {
		t.Fatalf("config after rejection: %+v, %v", got, err)
	}
	if err := rig.rt.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT count(*) FROM bots WHERE id = ? AND deleted_at IS NULL", "raced-bot")
		if err != nil {
			return err
		}
		defer rows.Close()
		var count int
		if !rows.Next() {
			return rows.Err()
		}
		if err := rows.Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("raced bot count = %d", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(rig.events) != 0 || len(rig.models) != 0 || len(rig.quotas.forgotten) != 0 {
		t.Fatal("rejected delete modified caches or emitted events")
	}
}
