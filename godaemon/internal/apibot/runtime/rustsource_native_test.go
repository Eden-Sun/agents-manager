package runtime

import (
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func TestNativeStartAndRetireSQLMatchTheRustSourcesVerbatim(t *testing.T) {
	read := func(path string) string {
		b, err := os.ReadFile("../../../../daemon/src/api_bot/" + path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for file, sqls := range map[string]map[string]string{
		"native_start.rs": {
			"sqlStartActiveRun": sqlStartActiveRun,
			"sqlStartSession":   sqlStartSession,
			"sqlStartInsertRun": sqlStartInsertRun,
			"sqlStartRunExists": sqlStartRunExists,
		},
		"explicit_retirement.rs": {
			"sqlRetireCandidate": sqlRetireCandidate,
			"sqlSessionExists":   sqlSessionExists,
		},
		"retention.rs": {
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
