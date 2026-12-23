package c7

import (
	"database/sql"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"net/http"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestLiveSmoke(t *testing.T) {
	dir := os.Getenv("AGM_GO_LIVE_DATA_DIR")
	if dir == "" {
		t.Skip("set AGM_GO_LIVE_DATA_DIR to the live data dir to run the read-only smoke test")
	}
	conn, err := db.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	token, err := auth.LoadUIToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := auth.Middleware(auth.Resolver{DB: conn, UIToken: auth.Fixed(token)})(routesHandler())
	depstest.Live(t, deps.Deps{DB: conn, UIToken: auth.Fixed(uiToken)})
	t.Cleanup(deps.Reset)

	var sid string
	err = conn.QueryRow("SELECT id FROM schedules WHERE deleted_at IS NULL ORDER BY created_at LIMIT 1").Scan(&sid)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	paths := []string{"/api/drafts", "/api/intents", "/api/panes", "/api/panes?unowned=1"}
	if sid != "" {
		paths = append(paths, "/api/schedules/"+sid, "/api/schedules/"+sid+"/history")
	}
	for _, p := range paths {
		if rec := do(h, p, map[string]string{"X-AM-Token": token}); rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d", p, rec.Code)
		}
	}
}
