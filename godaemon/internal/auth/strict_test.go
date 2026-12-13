package auth

import (
	"errors"
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestBotRowThatDoesNotDecodeIs503LikeRustDbBot(t *testing.T) {
	rv := newResolverWith(t, `UPDATE bots SET name = X'61' WHERE id = 'bot-a';
UPDATE projects SET mode = CAST(X'FF' AS TEXT) WHERE id = 'pb';`)
	if rec := call(rv, "GET", "/api/state", botHeaders("bot-a", botToken)); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("bot row with a BLOB name: %d, want 503", rec.Code)
	}
	if _, _, err := rv.bot("bot-a"); !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("bot lookup: %v, want ErrColumnDecode", err)
	}
	if _, _, err := rv.project("pb"); !errors.Is(err, db.ErrColumnDecode) {
		t.Fatalf("project lookup with invalid UTF-8 mode: %v, want ErrColumnDecode", err)
	}
	if rec := call(rv, "GET", "/api/state", botHeaders("bot-b", otherToken)); rec.Code != http.StatusOK {
		t.Fatalf("a decodable bot row still resolves: %d", rec.Code)
	}
}
