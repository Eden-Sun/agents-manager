package meeting

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestTheLeadOfAProject(t *testing.T) {
	raw, err := os.ReadFile("testdata/lead.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Mode, Lead string
		Entry            *[]string `json:"entry"`
		Bots             []struct {
			ID        string
			Role      *string
			Primary   bool
			Position  int     `json:"primary_position"`
			CreatedAt string  `json:"created_at"`
			ManagedBy string  `json:"managed_by"`
			Parent    *string `json:"parent_bot_id"`
		}
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatal(len(cases), err)
	}
	ctx := context.Background()
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			s, _ := testdb.ShadowStore(t, `INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','P','x'),('q','/tmp/q','Q','x');
 INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,is_primary) VALUES ('else','q','else','claude','else','x',1);`)
			exec := func(stmt string, args ...any) {
				t.Helper()
				if err := s.Write(ctx, func(q db.CoreConn) error { _, err := q.ExecContext(ctx, stmt, args...); return err }); err != nil {
					t.Fatal(err)
				}
			}
			lead := func(project string) (id string) {
				t.Helper()
				if err := s.Read(func(q db.CoreConn) (err error) { id, err = Lead(ctx, q, project); return err }); err != nil {
					t.Fatal(err)
				}
				return id
			}
			exec("UPDATE projects SET mode=? WHERE id='p'", c.Mode)
			for _, b := range c.Bots {
				if b.ManagedBy == "" {
					b.ManagedBy = "user"
				}
				exec("INSERT INTO bots (id,project_id,name,kind,hook_token,created_at,role,is_primary,primary_position,managed_by) VALUES (?,'p',?,'claude',?,?,?,?,?,?)",
					b.ID, b.ID, b.ID, b.CreatedAt, b.Role, b.Primary, b.Position, b.ManagedBy)
			}
			for _, b := range c.Bots {
				exec("UPDATE bots SET parent_bot_id=? WHERE id=?", b.Parent, b.ID)
			}
			if got := lead("p"); got != c.Lead {
				t.Errorf("lead %q, want %q", got, c.Lead)
			}
			if got := lead("nothing"); got != "" {
				t.Errorf("an unknown project has the lead %q", got)
			}
			entry := func(project, id string) bool {
				t.Helper()
				ok := false
				if err := s.Read(func(q db.CoreConn) (err error) { ok, err = IsEntry(ctx, q, project, id); return err }); err != nil {
					t.Fatal(err)
				}
				return ok
			}
			entries := []string{}
			if c.Entry != nil {
				entries = *c.Entry
			} else if c.Lead != "" {
				entries = []string{c.Lead}
			}
			for _, b := range c.Bots {
				want := false
				for _, e := range entries {
					want = want || e == b.ID
				}
				if got := entry("p", b.ID); got != want {
					t.Errorf("entry(%q) = %v, want %v", b.ID, got, want)
				}
			}
			if entry("p", "nothing") || entry("p", "") || entry("", "m") || entry("nothing", "m") {
				t.Error("an unknown bot or project is an entry")
			}
			exec("UPDATE projects SET deleted_at='x' WHERE id='p'")
			if got := lead("p"); got != "" {
				t.Errorf("a deleted project has the lead %q", got)
			}
			for _, e := range entries {
				if entry("p", e) {
					t.Errorf("a bot of a deleted project is an entry: %q", e)
				}
			}
		})
	}
}
