package projects

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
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
	depstest.Live(t, deps.Deps{DB: conn, UIToken: auth.Fixed(token)})

	rows, err := conn.Query("SELECT id FROM projects WHERE deleted_at IS NULL")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	mux := routes.Handler(http.NotFoundHandler())
	for _, id := range ids {
		for _, suffix := range []string{"deleted-bots", "panes", "lineage", "lineage/stats", "schedules"} {
			req := httptest.NewRequest(http.MethodGet, "/api/projects/"+id+"/"+suffix, nil)
			req.Host = "127.0.0.1"
			req.Header.Set("X-AM-Token", token)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/projects/<project>/%s: status %d", suffix, rec.Code)
			}
		}
	}
}
