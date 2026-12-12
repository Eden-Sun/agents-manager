package shadow

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestHTTPIDsBindDatabaseRows(t *testing.T) {
	const a, b, c, d = "01M9FT0000000000000000000A", "01M9FT0000000000000000000B", "01M9FT0000000000000000000C", "01M9FT0000000000000000000D"
	open := func(t *testing.T) *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if _, err := db.Exec(`CREATE TABLE turns(id TEXT PRIMARY KEY, body TEXT);
CREATE TABLE messages(id TEXT PRIMARY KEY, turn_id TEXT REFERENCES turns(id));`); err != nil {
			t.Fatal(err)
		}
		return db
	}
	for _, refs := range []bool{false, true} {
		for _, tc := range []struct {
			name, expected, actual              string
			writeFirst, differentBody, wrongRef bool
		}{
			{"wrongGoID", a, c, false, false, false},
			{"laterResponse", a, c, true, false, false},
			{"wrongRustID", c, b, true, false, false},
			{"fallback", a, c, false, true, false},
			{"correct", a, b, false, false, false},
			{"background", c, d, true, false, false},
			{"wrongReference", a, b, true, false, true},
		} {
			t.Run(fmt.Sprintf("refs=%t/%s", refs, tc.name), func(t *testing.T) {
				initDB, exp, act := open(t), open(t), open(t)
				env := &Env{}
				post := func() {
					t.Helper()
					driver := P2HTTPDriver{handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						fmt.Fprintf(w, `{"id":"%s"}`, b)
					})}
					raw, err := json.Marshal(HTTPEntry{Method: "POST", Path: "/api/test", Status: 200, ResBody: json.RawMessage(`{"id":"` + a + `"}`)})
					if err != nil {
						t.Fatal(err)
					}
					if ok, err := driver.handleHTTP(t.Context(), env, TraceEntry{Raw: raw}); !ok || err != nil || env.IDs.Reverse()[b] != a {
						t.Fatalf("POST handled=%v err=%v ids=%v", ok, err, env.IDs.Reverse())
					}
				}
				if !tc.writeFirst {
					post()
				}
				insert := func(db *sql.DB, id, body string) {
					t.Helper()
					if _, err := db.Exec("INSERT INTO turns VALUES (?,?)", id, body); err != nil {
						t.Fatal(err)
					}
				}
				insert(exp, tc.expected, "same")
				body := "same"
				if tc.differentBody {
					body = "different"
				}
				insert(act, tc.actual, body)
				if tc.wrongRef {
					for _, db := range []*sql.DB{exp, act} {
						insert(db, c, "other")
						ref := a
						if db == act {
							ref = c
						}
						if _, err := db.Exec("INSERT INTO messages VALUES ('m',?)", ref); err != nil {
							t.Fatal(err)
						}
					}
				}
				if tc.writeFirst {
					post()
				}
				rep, err := DiffDB(t.Context(), initDB, exp, act, DiffOptions{NormalizeNewULIDs: true, RemapULIDRefs: refs, ActualIDs: env.IDs.Reverse()})
				if err != nil {
					t.Fatal(err)
				}
				switch tc.name {
				case "correct", "background":
					if rep.RowsMatched != 1 || rep.RowsDiff != 0 || len(rep.Diffs) != 0 {
						t.Fatalf("expected one match: %+v", rep)
					}
				case "wrongReference":
					if rep.RowsDiff != 1 || len(rep.Diffs) != 1 || rep.Diffs[0].Table != "messages" || rep.Diffs[0].Column != "turn_id" || rep.Diffs[0].Kind != "column_mismatch" {
						t.Fatalf("wrong reference: %+v", rep.Diffs)
					}
				default:
					actual := tc.actual
					if actual == b {
						actual = a
					}
					want := map[string]string{"missing_row": "id=" + tc.expected, "extra_row": "id=" + actual}
					for _, diff := range rep.Diffs {
						if diff.Table != "turns" || want[diff.Kind] != diff.RowKey {
							t.Fatalf("unexpected diff: %+v", diff)
						}
						delete(want, diff.Kind)
					}
					if len(want) != 0 || rep.RowsDiff != 2 {
						t.Fatalf("missing differences %v: %+v", want, rep.Diffs)
					}
				}
			})
		}
	}
}
