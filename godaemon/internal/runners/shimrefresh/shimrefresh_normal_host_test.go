package shimrefresh

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
)

const normalOnlySeed = "INSERT INTO projects(id,path,label,created_at,host,mode) VALUES('p-live','/test/p-live','live','t','builder','normal');\n"

func TestAStaleShimOnANormalHostIsMarkedButRaisesNoExpertAlert(t *testing.T) {
	f := newFixture(t, normalOnlySeed)
	f.svc.settle(context.Background(), "builder", herdrshim.RemoteSync{Failed: []string{"/d cargo"}})
	if len(f.stale) != 1 || f.stale[0].why == nil {
		t.Fatalf("stale = %+v, want the host marked stale", f.stale)
	}
	var alerts int
	if err := f.conn.QueryRow("SELECT COUNT(*) FROM supervisor_inbox WHERE event_key = 'expert-remote-shim-stale:builder'").Scan(&alerts); err != nil {
		t.Fatal(err)
	}
	if alerts != 0 {
		t.Fatalf("a normal host raised %d expert alerts, want none", alerts)
	}
}
