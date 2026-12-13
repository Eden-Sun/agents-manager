package db

import (
	"database/sql"
	"testing"
)

func TestStrictNullBoolFollowsSqlxOptionBool(t *testing.T) {
	t.Parallel()
	ctx := testContext()
	cs := apiStore(t)
	if err := cs.Read(func(q CoreConn) error {
		var b sql.NullBool
		if _, err := scanOne(ctx, q, "SELECT NULL", nil, StrictDests(&b)...); err != nil || b.Valid {
			t.Fatalf("NULL = %+v (%v), want invalid", b, err)
		}
		if _, err := scanOne(ctx, q, "SELECT 2", nil, StrictDests(&b)...); err != nil || b != (sql.NullBool{Bool: true, Valid: true}) {
			t.Fatalf("2 = %+v (%v), want true", b, err)
		}
		if _, err := scanOne(ctx, q, "SELECT 0", nil, StrictDests(&b)...); err != nil || b != (sql.NullBool{Valid: true}) {
			t.Fatalf("0 = %+v (%v), want false", b, err)
		}
		_, err := scanOne(ctx, q, "SELECT '1'", nil, StrictDests(&b)...)
		mustDecodeFail(t, err, "NullBool from TEXT")
		_, err = scanOne(ctx, q, "SELECT X'01'", nil, StrictDests(&b)...)
		mustDecodeFail(t, err, "NullBool from BLOB")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
