package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func TestShadowAdoptRejectsIDAlreadyInAnotherProject(t *testing.T) {
	c := shadowCore(t, func(o *options) {
		o.port = 17788
		seed := "[server]\nlisten='127.0.0.1:17789'\n\n[[projects]]\nid='p1'\npath='/tmp/members-p1'\nlabel='p1'\nhost='local'\nmode='expert'\n\n[[projects.bots]]\nid='boss1'\nname='boss1'\nkind='claude'\nrole='manager'\n\n[[projects]]\nid='p2'\npath='/tmp/members-p2'\nlabel='p2'\nhost='local'\nmode='expert'\n\n[[projects.bots]]\nid='boss2'\nname='boss2'\nkind='claude'\nrole='manager'\n\n[[projects.bots]]\nid='kid'\nname='kid'\nkind='claude'\n"
		if err := os.WriteFile(filepath.Join(o.dataDir, "config.toml"), []byte(seed), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	_, err := c.conn.Exec(`INSERT INTO projects(id,path,label,host,mode,created_at) VALUES ('p1','/tmp/members-p1','p1','local','expert','t'),('p2','/tmp/members-p2','p2','local','expert','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,managed_by,created_at) VALUES ('boss1','p1','boss1','claude','fake1','user','t'),('boss2','p2','boss2','claude','fake2','user','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,managed_by,parent_bot_id,created_at) VALUES ('kid','p1','kid','claude','fake3','child','boss1','t')`)
	if err != nil {
		t.Fatal(err)
	}
	before, dbBefore := hookSnapshot(t, c)
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		t.Fatal(err)
	}
	oldP2 := cfg.Projects[1].Bots[1]
	unhandled := depstest.Live(t, deps.Deps{DB: c.conn, DataDir: c.shadowRoot, UIToken: auth.Fixed("fake-ui-token")})
	req := httptest.NewRequest(http.MethodPost, "/api/bots/kid/member", strings.NewReader(`{"role":"advisor"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AM-Token", "fake-ui-token")
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"reason":"member_config_failed"`) {
		t.Errorf("response = %d %s", w.Code, w.Body)
	}
	if seen := unhandled.Seen(); len(seen) != 0 {
		t.Errorf("requests that reached no Go handler: %v", seen)
	}
	after, dbAfter := hookSnapshot(t, c)
	if before != after || !reflect.DeepEqual(dbBefore, dbAfter) {
		t.Error("rejected adoption changed config or DB")
	}
	var managed string
	if err := c.conn.QueryRow("SELECT managed_by FROM bots WHERE id='kid'").Scan(&managed); err != nil || managed != "child" {
		t.Fatalf("managed_by=%q err=%v", managed, err)
	}
	cfg, err = c.hosts.cfg.Get()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range cfg.Projects[0].Bots {
		if b.ID != nil && *b.ID == "kid" {
			t.Error("p1 gained the duplicate")
		}
	}
	if !reflect.DeepEqual(oldP2, cfg.Projects[1].Bots[1]) {
		t.Error("p2 entry changed")
	}
}
