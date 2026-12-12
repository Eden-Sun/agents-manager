package preview

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAStartBodyOverTheLimitIsRefusedBeforeTheServiceRuns(t *testing.T) {
	a := &Assembled{Missing: func() string { return "" }}
	Install(a)
	defer Reset(a)
	body := `{"dir":"` + strings.Repeat("a", MaxStartBody) + `"}`
	w := httptest.NewRecorder()
	serveStart(w, httptest.NewRequest("POST", "/api/bots/b1/preview", strings.NewReader(body)))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "too large") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
