package quota

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type logoutTokenHost struct{ connected bool }

func (h logoutTokenHost) Connected(context.Context, ports.HostFence) bool { return h.connected }
func (logoutTokenHost) LocalHome() (string, bool)                         { return "", false }

func TestAgyLogoutOnlyClearsTheLoggedOutAccountsQuotaAndPersistentCache(t *testing.T) {
	f := newAgyFixture(t, nil)
	f.tools["fixture-remote"] = f.tools["m4p"]
	dbStore, _ := testdb.ShadowStore(t, "")
	var cache qm.SQLCache
	if err := dbStore.Read(func(conn db.CoreConn) error { cache.DB = conn.(*sql.DB); return nil }); err != nil {
		t.Fatal(err)
	}
	store := qm.NewStore(t.TempDir(), nil, nil, cache, nil)
	q := qm.Quota{UpdatedAt: "2026-12-12T00:00:00.000Z", SevenDay: &qm.Window{UsedPct: 2}}
	store.Set("fixture-remote", "agy", q)
	store.Set("fixture-remote", "agy:other", q)
	store.Set("local", "agy", q)
	f.d.Store = store
	log := portstest.NewCallLog()
	exec := portstest.NewFakeHostExecPort(log)
	exec.SetExecResult(RemoteLogoutScript, ports.ExecResult{Stdout: "AM_REMOVED\n"})
	var cleared []map[string]any
	l := AgyLogout{Deps: *f.d, Token: NewAgyTokenProbe(exec, nil, logoutTokenHost{connected: true}),
		Emit: func(_ context.Context, kind string, payload map[string]any) {
			if kind != "quota_updated" {
				t.Errorf("extra event: %s", kind)
			}
			cleared = append(cleared, payload)
		},
	}
	if removed, err := l.Logout(t.Context(), "fixture-remote"); !removed || err != nil {
		t.Fatalf("logout = %v %v", removed, err)
	}
	gotCalls := log.Snapshot()
	if len(gotCalls) != 1 || gotCalls[0].Detail["host"] != "fixture-remote" || gotCalls[0].Detail["cmd"] != RemoteLogoutScript {
		t.Fatalf("remote calls = %+v", gotCalls)
	}
	if _, ok := store.Get("fixture-remote/agy"); ok {
		t.Fatal("logged-out quota still in memory")
	}
	for _, key := range []string{"fixture-remote/agy:other", "agy"} {
		if got, ok := store.Get(key); !ok || got.SevenDay == nil || got.SevenDay.UsedPct != 2 {
			t.Fatalf("unrelated quota %q was changed: %+v", key, got)
		}
	}
	rows, err := cache.LoadAll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, row := range rows {
		keys = append(keys, row.Key)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"agy", "fixture-remote/agy:other"}) {
		t.Fatalf("persistent quotas = %v", keys)
	}
	if !reflect.DeepEqual(cleared, []map[string]any{{"kind": "fixture-remote/agy", "host": "fixture-remote", "quota": nil}}) {
		t.Fatalf("events = %+v", cleared)
	}
}
