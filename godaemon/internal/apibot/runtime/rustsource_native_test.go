package runtime

import (
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func TestNativeStartAndRetireSQLMatchTheRustSourcesVerbatim(t *testing.T) {
	t.Parallel()
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for file, sqls := range map[string]map[string]string{
		"../../../../daemon/src/api_bot/native_start.rs": {
			"sqlStartActiveRun": sqlStartActiveRun,
			"sqlStartSession":   sqlStartSession,
			"sqlStartInsertRun": sqlStartInsertRun,
			"sqlStartRunExists": sqlStartRunExists,
		},
		"../../../../daemon/src/api_bot/explicit_retirement.rs": {
			"sqlRetireCandidate": sqlRetireCandidate,
			"sqlSessionExists":   sqlSessionExists,
		},
		"../../../../daemon/src/api_bot/retention.rs": {
			"sqlHasReceipt":  sqlHasReceipt,
			"sqlReceiptPage": sqlReceiptPage,
		},
	} {
		src := read(file)
		for name, sql := range sqls {
			for _, part := range strings.Split(sql, kinds.APISQLList) {
				if !strings.Contains(src, part) {
					t.Errorf("%s drifted: %s", file, name)
				}
			}
			if strings.Contains(sql, kinds.APISQLList) && !strings.Contains(src, "api_kinds_sql!()") {
				t.Errorf("%s no longer splices the API kinds: %s", file, name)
			}
		}
	}
}
