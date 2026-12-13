package quota

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestBotHostsFailsOnABlobOrInvalidUTF8HostLikeSqlx(t *testing.T) {
	t.Parallel()
	for name, host := range map[string]string{"blob": "X'72656d6f746531'", "invalid utf-8": "CAST(X'FF' AS TEXT)"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, _ := testdb.ShadowStore(t, limitsSeed)
			read := func() (map[string]string, error) {
				var hosts map[string]string
				err := store.Read(func(q db.CoreConn) error {
					var err error
					hosts, err = BotHosts(context.Background(), q)
					return err
				})
				return hosts, err
			}
			if err := store.Write(context.Background(), func(q db.CoreConn) error {
				_, err := q.ExecContext(context.Background(), "UPDATE projects SET host="+host+" WHERE id='p1'")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if hosts, err := read(); !errors.Is(err, db.ErrColumnDecode) {
				t.Fatalf("hosts = %v, %v; want ErrColumnDecode as Rust's query_as::<(String, String)>", hosts, err)
			}
		})
	}
}
