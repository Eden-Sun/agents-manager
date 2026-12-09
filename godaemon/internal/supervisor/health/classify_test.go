package health

import (
	"os"
	"strings"
	"testing"
)

func TestClassifySQLMatchesTheRustRolesVerbatim(t *testing.T) {
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/roles.rs")
	if err != nil {
		t.Fatal(err)
	}
	rust := string(src)
	for name, sql := range map[string]string{
		"selectUnclassifiedInbox":   selectUnclassifiedInbox,
		"repeatsRecentWakeTemplate": repeatsRecentWakeTemplate,
		"setInboxRoleWake":          setInboxRoleWake,
	} {
		if !strings.Contains(rust, sql) {
			t.Errorf("%s is not verbatim in roles.rs:\n%s", name, sql)
		}
	}
	if !strings.Contains(rust, "REPEAT_WAKE_BACKOFF_SECS: i64 = 12 * 3600") {
		t.Error("repeat backoff window drifted from roles.rs")
	}
}
