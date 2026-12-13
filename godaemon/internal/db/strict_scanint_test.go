package db

import "testing"

func TestScanIntTakesOnlyAnIntegerLikeSqlxI64(t *testing.T) {
	t.Parallel()
	ctx := testContext()
	cs := apiStore(t)
	if err := cs.Read(func(q CoreConn) error {
		if n, err := scanInt(ctx, q, "SELECT 5"); err != nil || n != 5 {
			t.Fatalf("INTEGER = %d, %v", n, err)
		}
		if n, err := scanInt(ctx, q, "SELECT NULL"); err != nil || n != 0 {
			t.Fatalf("NULL = %d, %v, want 0", n, err)
		}
		_, err := scanInt(ctx, q, "SELECT 5.0")
		mustDecodeFail(t, err, "scanInt from REAL")
		_, err = scanInt(ctx, q, "SELECT '5'")
		mustDecodeFail(t, err, "scanInt from TEXT")
		_, err = scanExists(ctx, q, "SELECT X'01'")
		mustDecodeFail(t, err, "scanExists from BLOB")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
