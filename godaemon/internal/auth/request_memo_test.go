package auth

import (
	"database/sql"
	"net/http"
	"testing"
)

func TestOneRequestReadsABotRowAndItsRoleOnceAndTheNextRequestReadsThemAgain(t *testing.T) {
	stored := newResolverWith(t, refreshRoleSeed)
	if stored.memo != nil {
		t.Fatal("a stored resolver must not carry one request's rows into the next")
	}
	rv := stored.perRequest()
	first, found, err := rv.bot("bot-a")
	if err != nil || !found || first.name != "a" {
		t.Fatal(first, found, err)
	}
	if role, err := rv.roleOf("bot-p"); err != nil || role != "patrol" {
		t.Fatal(role, err)
	}
	var seq int
	var name, file string
	if err := stored.DB.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	rw, err := sql.Open("sqlite", "file:"+file+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	if _, err := rw.Exec(`UPDATE bots SET name = 'renamed' WHERE id = 'bot-a'; DELETE FROM supervisors`); err != nil {
		t.Fatal(err)
	}
	again, _, _ := rv.bot("bot-a")
	role, _ := rv.roleOf("bot-p")
	if again.name != "a" || role != "patrol" {
		t.Fatalf("within one request the row and role are read once: %q %q", again.name, role)
	}
	if _, found, _ := rv.bot("no-such-bot"); found {
		t.Fatal("a missing bot stays missing")
	}
	next := stored.perRequest()
	fresh, _, _ := next.bot("bot-a")
	role, _ = next.roleOf("bot-p")
	if fresh.name != "renamed" || role != "" {
		t.Fatalf("the next request must see the change: %q %q", fresh.name, role)
	}
	if rec := call(stored, "GET", "/api/quota?refresh=1", botHeaders("bot-p", "bot-token-patrol-0123456789abcdef")); rec.Code != http.StatusForbidden {
		t.Fatalf("a bot that lost its role is refused on the very next request, got %d", rec.Code)
	}
}
