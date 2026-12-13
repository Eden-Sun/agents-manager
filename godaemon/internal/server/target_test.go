package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestTargetsTheRustParserRejectsAreRefusedBeforeRouting(t *testing.T) {
	reached := 0
	h := Standalone(fstest.MapFS{}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached++
		w.WriteHeader(http.StatusTeapot)
	}), always)
	status := func(target string) int {
		r := httptest.NewRequest(http.MethodPut, "/", nil)
		r.RequestURI = target
		r.URL.Path = "/x"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for _, target := range []string{"/a<b", "/a>b", "/a`b", "/a\x7fb", "/a\xffb", "/a?q=<", "/a?q=>", "/a?q=\"", "/a#b", "/a?q=#"} {
		if got := status(target); got != http.StatusBadRequest {
			t.Fatalf("%q = %d, want 400", target, got)
		}
	}
	if reached != 0 {
		t.Fatalf("a refused target reached the upstream %d times", reached)
	}
	for _, target := range []string{"/a%3Cb", "/a\"{}|^\\b", "/中", "/a?q=`{}", "/a%23b"} {
		if got := status(target); got != http.StatusTeapot {
			t.Fatalf("%q = %d, want it forwarded", target, got)
		}
	}
}
