package pickapi

import (
	"fmt"
	"net/http"
	"testing"
)

func TestARulePutWithoutKeyOrPoolIsRefusedAndSavesNothing(t *testing.T) {
	r := newRig(t)
	for _, body := range []string{
		`{"text":"Gemini only for Neon"}`,
		`{"key":"claude:cc0","text":"Gemini only for Neon"}`,
		`{"pool":"main","text":"Gemini only for Neon"}`,
		`{"fields":{"use":"sparing"}}`,
	} {
		code, out := r.call(put, http.MethodPut, "/x", body, "")
		if code != http.StatusBadRequest {
			t.Fatal(body, code, out)
		}
	}
	_, out := r.call(list, http.MethodGet, "/x", "", "")
	if fmt.Sprint(out["rules"]) != "[]" {
		t.Fatal(out["rules"])
	}
}
