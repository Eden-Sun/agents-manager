package db

import (
	"errors"
	"testing"
)

func mustDecodeFail(t *testing.T, err error, what string) {
	t.Helper()
	if !errors.Is(err, ErrColumnDecode) {
		t.Fatalf("%s: got %v, want ErrColumnDecode", what, err)
	}
}

func TestScalarStringReadsRejectBlobAndBadUTF8LikeSqlx(t *testing.T) {
	t.Parallel()
	ctx := testContext()
	cs := apiStore(t)
	read := func(fn func(q CoreConn) error) error { return cs.Read(fn) }

	if err := apiExec(t, cs, "INSERT INTO shared_bots(bot_id,profile,workspace,created_at) VALUES('a','restricted',X'2F77',?)", Now()); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"X'2F77'", "CAST(X'FF' AS TEXT)"} {
		if err := apiExec(t, cs, "UPDATE shared_bots SET workspace="+bad+" WHERE bot_id='a'"); err != nil {
			t.Fatal(err)
		}
		mustDecodeFail(t, read(func(q CoreConn) error { _, err := ShareWorkspace(ctx, q, "a"); return err }), "ShareWorkspace "+bad)
		mustDecodeFail(t, read(func(q CoreConn) error { _, err := CagedWorkspace(ctx, q, "a"); return err }), "CagedWorkspace "+bad)

		if err := apiExec(t, cs, "UPDATE projects SET handed_off_to="+bad+", host="+bad+" WHERE id='p'"); err != nil {
			t.Fatal(err)
		}
		mustDecodeFail(t, read(func(q CoreConn) error { _, err := BotHandedOffTo(ctx, q, "a"); return err }), "BotHandedOffTo "+bad)
		mustDecodeFail(t, read(func(q CoreConn) error { _, err := BotHost(ctx, q, "a"); return err }), "BotHost "+bad)
	}

	if err := apiExec(t, cs, "UPDATE projects SET handed_off_to=NULL, host='h1' WHERE id='p'"); err != nil {
		t.Fatal(err)
	}
	if err := read(func(q CoreConn) error {
		to, err := BotHandedOffTo(ctx, q, "a")
		if err != nil || to != nil {
			t.Fatalf("handed_off_to NULL = %v (%v), want nil", to, err)
		}
		host, err := BotHost(ctx, q, "a")
		if err != nil || host != "h1" {
			t.Fatalf("host = %q (%v)", host, err)
		}
		null, err := scalarString(ctx, q, "SELECT NULL")
		if err != nil || null == nil || *null != "" {
			t.Fatalf("NULL into String = %v (%v), want empty string like sqlx", null, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestListUpdateRestartRejectsBadUTF8BotID(t *testing.T) {
	t.Parallel()
	ctx := testContext()
	cs := apiStore(t)
	if err := cs.Write(ctx, func(q CoreConn) error {
		bot := NewBot("x", "p", "x", "claude", "fixture", Now())
		if err := Insert(ctx, q, &bot); err != nil {
			return err
		}
		_, err := execN(ctx, q, "UPDATE bots SET id=CAST(X'FF' AS TEXT) WHERE id='x'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := apiExec(t, cs, "INSERT INTO bot_update_restart(bot_id,requested_at) VALUES(CAST(X'FF' AS TEXT),?)", Now()); err != nil {
		t.Fatal(err)
	}
	mustDecodeFail(t, cs.Read(func(q CoreConn) error { _, err := ListUpdateRestart(ctx, q); return err }), "ListUpdateRestart")
}

func TestReceiptReadsRejectBlobFinalText(t *testing.T) {
	t.Parallel()
	ctx := testContext()
	cs := apiStore(t)
	if err := apiExec(t, cs, "INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,checkpoint_json,created_at,updated_at,expires_at) VALUES('s','a','ra','ta1',1,'{}',?,?,?)", Now(), Now(), IsoIn(3600)); err != nil {
		t.Fatal(err)
	}
	if err := apiExec(t, cs, "INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,final_text,created_at) VALUES('s','a','ra','ta1',1,0,'completed',X'6869',?)", Now()); err != nil {
		t.Fatal(err)
	}
	key := ReceiptKey{Session: "s", Bot: "a", Run: "ra", Turn: "ta1", Generation: 1}
	mustDecodeFail(t, cs.Read(func(q CoreConn) error { _, _, err := ReceiptLoad(ctx, q, key); return err }), "ReceiptLoad")
	mustDecodeFail(t, cs.Read(func(q CoreConn) error { _, _, err := receiptFind(ctx, q, "s", "ta1"); return err }), "receiptFind")
	mustDecodeFail(t, cs.Read(func(q CoreConn) error { _, _, err := ReceiptStartupPage(ctx, q, nil, 10); return err }), "ReceiptStartupPage")

	if err := apiExec(t, cs, "UPDATE api_bot_join_receipts SET final_text='hi'"); err != nil {
		t.Fatal(err)
	}
	if err := cs.Read(func(q CoreConn) error {
		r, ok, err := ReceiptLoad(ctx, q, key)
		if err != nil || !ok || r.FinalText == nil || *r.FinalText != "hi" {
			t.Fatalf("ReceiptLoad = %+v %v (%v)", r, ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStuckAPIBotSkipsBlobCheckpointLikeRust(t *testing.T) {
	t.Parallel()
	ctx := testContext()
	cs := apiStore(t)
	if err := apiExec(t, cs, "INSERT INTO api_bot_sessions(id,bot_id,generation,checkpoint_json,created_at,updated_at,expires_at) VALUES('s','a',1,CAST('{\"api_pending\":true}' AS BLOB),?,?,?)", Now(), Now(), IsoIn(3600)); err != nil {
		t.Fatal(err)
	}
	stuck, err := StuckClaudeAPIBotsInDB(ctx, cs, apiEpoch, apiEpoch)
	if err != nil || len(stuck) != 0 {
		t.Fatalf("stuck = %+v (%v), want none: Rust drops the session when checkpoint_json is not TEXT", stuck, err)
	}
	if err := apiExec(t, cs, "UPDATE api_bot_sessions SET checkpoint_json='{\"api_pending\":true}'"); err != nil {
		t.Fatal(err)
	}
	stuck, err = StuckClaudeAPIBotsInDB(ctx, cs, apiEpoch, apiEpoch)
	if err != nil || len(stuck) != 1 || stuck[0].BotID != "a" {
		t.Fatalf("stuck = %+v (%v), want bot a", stuck, err)
	}
}
