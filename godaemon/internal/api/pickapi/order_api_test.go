package pickapi

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
)

func TestTheOrderIsSavedAloneAndReadBackWithItsEffectiveForm(t *testing.T) {
	r := newRig(t)
	code, out := r.call(put, http.MethodPut, "/x", `{"order":["near_reset","use","queue"]}`, "")
	if code != http.StatusOK || fmt.Sprint(out["order"]) != "[near_reset use queue]" {
		t.Fatal(code, out)
	}
	_, out = r.call(list, http.MethodGet, "/x", "", "")
	if fmt.Sprint(out["order"]) != "[near_reset use queue]" ||
		fmt.Sprint(out["order_effective"]) != "[near_reset use queue state quota_pace prefer_model]" ||
		fmt.Sprint(out["order_names"]) != "[use state quota_pace prefer_model near_reset queue]" {
		t.Fatal(out)
	}
	_, out = r.call(preview, http.MethodGet, "/x", "", "")
	if fmt.Sprint(out["order"]) != "[near_reset use queue state quota_pace prefer_model]" {
		t.Fatal(out)
	}
}

func TestABadOrderIsRejectedAndNothingIsSaved(t *testing.T) {
	r := newRig(t)
	r.call(put, http.MethodPut, "/x", `{"order":["state"]}`, "")
	for body, names := range map[string][]string{
		`{"order":["bogus"]}`:                              {"bogus", "use", "near_reset", "queue"},
		`{"order":["use","use"]}`:                          {"use"},
		`{"order":["state"],"key":"claude","pool":"main"}`: {"order"},
		`{"order":["state"],"fields":{"use":"sparing"}}`:   {"order"},
	} {
		code, out := r.call(put, http.MethodPut, "/x", body, "")
		msg := fmt.Sprint(out)
		if code != http.StatusBadRequest {
			t.Fatal(body, code, out)
		}
		for _, name := range names {
			if !strings.Contains(msg, name) {
				t.Fatal(body, msg)
			}
		}
	}
	_, out := r.call(list, http.MethodGet, "/x", "", "")
	if fmt.Sprint(out["order"]) != "[state]" {
		t.Fatal(out)
	}
}

func TestAnEmptyOrderResetsToTheDefault(t *testing.T) {
	r := newRig(t)
	r.call(put, http.MethodPut, "/x", `{"order":["queue"]}`, "")
	if code, _ := r.call(put, http.MethodPut, "/x", `{"order":[]}`, ""); code != http.StatusOK {
		t.Fatal(code)
	}
	_, out := r.call(list, http.MethodGet, "/x", "", "")
	if fmt.Sprint(out["order"]) != "[]" || fmt.Sprint(out["order_effective"]) != "[use state quota_pace prefer_model]" {
		t.Fatal(out)
	}
}

func TestShadowRowsShowTheOrderTheyUsedAndOldRowsShowNothing(t *testing.T) {
	r := newRig(t)
	if err := r.d.Log.Append(pickrules.Row{At: "2026-12-01T00:00:00Z", Target: "bot:auto:cheap"}); err != nil {
		t.Fatal(err)
	}
	if err := r.d.Log.Append(pickrules.Row{At: "2026-12-02T00:00:00Z", Target: "bot:auto:cheap", Order: []string{"queue", "use"}}); err != nil {
		t.Fatal(err)
	}
	_, out := r.call(shadow, http.MethodGet, "/x", "", "")
	rows := out["rows"].([]any)
	newest, oldest := rows[0].(map[string]any), rows[1].(map[string]any)
	if fmt.Sprint(newest["order"]) != "[queue use]" {
		t.Fatal(newest)
	}
	if _, ok := oldest["order"]; ok {
		t.Fatal(oldest)
	}
}
