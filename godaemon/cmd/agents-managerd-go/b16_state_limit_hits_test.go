package main

import (
	"database/sql"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestStateStillReturnsItsProjectsWhenTheLimitHitBatchCannotReadRuns(t *testing.T) {
	e := b1Core(t)
	c := e.c
	quotaStore := quota.NewStore(t.TempDir(), c.run.peers.quotaIDs, c.run.peers.quotaHosts, c.run.quotaCache, nil)
	bucket, until := "five_hour", "9999-01-01T00:00:00.000Z"
	lowpriority.MarkStarted("b7-b", &until, time.Unix(0, 0))
	t.Cleanup(func() { lowpriority.MarkStopped("b7-b") })
	if !quotaStore.RestoreLimitHit("local", "claude", quota.LimitHit{At: "2026-12-12T00:00:00Z", Message: "limit fixture", Bucket: &bucket, Until: &until}) {
		t.Fatal("could not seed the limit hit")
	}
	c.run.quotaStore = quotaStore
	state := func() map[string]any {
		return w7JSON(t, e.as(map[string]string{"X-AM-Token": bp1UIToken}, http.MethodGet, "/api/state"), http.StatusOK)
	}
	before := state()
	if got := w77LimitHit(t, before, "b7-b"); !reflect.DeepEqual(got, map[string]any{"message": "limit fixture", "until": until, "bucket": bucket}) {
		t.Fatalf("control state has hit %v", got)
	}
	broken, _ := testdb.ShadowStore(t, "")
	if err := broken.Read(func(conn db.CoreConn) error { return conn.(*sql.DB).Close() }); err != nil {
		t.Fatal(err)
	}
	c.lcErr.hits.c = &core{store: broken, run: c.run, rt: c.rt}
	after := state()
	if got := w77LimitHit(t, after, "b7-b"); got != nil || len(e.upstream()) != 0 {
		t.Fatalf("broken batch: hit %v, upstream calls %v", got, e.upstream())
	}
}
