package c1

import (
	"database/sql"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestS9ARoleBotWhoseRoleIsGoneReadsOnlyItsOwnDispatchedRows(t *testing.T) {
	dir, _, h := serve(t, "other")
	raw, err := sql.Open("sqlite", "file:"+db.Path(dir)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("UPDATE supervisor_roles SET bot_id = NULL WHERE role = 'responder'"); err != nil {
		t.Fatal(err)
	}
	got := versionsOf(t, decode(t, get(h, "/api/release-triage?kind=claude", oth))["rows"].([]any))
	if !reflect.DeepEqual(got, []string{"0.11.0"}) {
		t.Fatalf("the former role bot sees %v, want only its own dispatched 0.11.0 (not the other bot's 0.10.0 nor the empty 0.9.0)", got)
	}
}

func TestS9HerdrReadsAnEmptyLedgerThroughTheUserRoute(t *testing.T) {
	_, _, h := serve(t, "other")
	rec := get(h, "/api/release-triage?kind=herdr", user)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"rows":[]`) {
		t.Fatalf("herdr read got %d %s, want 200 with an empty rows array", rec.Code, rec.Body.String())
	}
}
