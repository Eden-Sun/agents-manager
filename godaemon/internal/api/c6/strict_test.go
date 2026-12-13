package c6

import (
	"net/http"
	"strings"
	"testing"
)

func TestSupervisorReadsRejectBlobAndBadUTF8ColumnsLikeSqlx(t *testing.T) {
	for _, tc := range []struct{ path, rows string }{
		{"/api/supervisor/approvals", `UPDATE supervisor_approvals SET purpose = X'72657374617274' WHERE id = 'a1';`},
		{"/api/supervisor/incidents?all=1", `UPDATE supervisor_incidents SET detail_json = CAST(X'FF' AS TEXT) WHERE id = 'i2';`},
		{"/api/supervisor/leases", `UPDATE supervisor_leases SET owner = X'6231' WHERE resource = 'build-slot';`},
		{"/api/supervisor/assignments/s1", `UPDATE supervisor_reviews SET actor = CAST(X'FF' AS TEXT) WHERE id = 'r1';`},
	} {
		h := chain(t, openSeeded(t, tc.rows))
		rec := do(h, tc.path, asUser)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"error":"upstream"`) {
			t.Fatalf("%s with a row that does not decode: status = %d body = %s", tc.path, rec.Code, rec.Body.String())
		}
	}
	h := chain(t, openSeeded(t, `UPDATE supervisor_approvals SET target_commit = NULL, purpose = 'restart' WHERE id = 'a1';`))
	if rec := do(h, "/api/supervisor/approvals", asUser); rec.Code != http.StatusOK {
		t.Fatalf("decodable rows: status = %d body = %s", rec.Code, rec.Body.String())
	}
}
