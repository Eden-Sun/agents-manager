package triageledger

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestSeesAllFailsOnAnUndecodableSupervisorBotLikeSqlx(t *testing.T) {
	for name, fix := range map[string]string{
		"blob patrol bot":           "UPDATE supervisors SET bot_id=CAST(bot_id AS BLOB);",
		"invalid utf-8 responder":   "UPDATE supervisor_roles SET bot_id=CAST(X'FF' AS TEXT) WHERE role='responder';",
		"blob responder, other bot": "UPDATE supervisor_roles SET bot_id=CAST(bot_id AS BLOB) WHERE role='responder';",
	} {
		t.Run(name, func(t *testing.T) {
			_, ro := testdb.Fresh(t, ledgerSeed+fix)
			bot := "resp-bot"
			if name == "blob patrol bot" {
				bot = "patrol-bot"
			}
			all, decided, err := SeesAll(context.Background(), ro, bot)
			if !errors.Is(err, db.ErrColumnDecode) {
				t.Fatalf("SeesAll(%s) = %v %v %v, want ErrColumnDecode", bot, all, decided, err)
			}
		})
	}
}
