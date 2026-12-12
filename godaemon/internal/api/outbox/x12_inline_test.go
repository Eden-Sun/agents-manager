package outbox_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDuplicatedInlineTakesTheLastValueLikeRust(t *testing.T) {
	f := setup(t, "outbox")
	d := f.outbox("b1")
	if err := os.WriteFile(filepath.Join(d, "note.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ query, want string }{
		{"path=note.txt&inline=1&inline=0", "attachment"},
		{"path=note.txt&inline=0&inline=1", "inline"},
	} {
		w := f.do(http.MethodGet, "/api/bots/b1/outbox/file?"+c.query)
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Disposition"), c.want) {
			t.Errorf("%s: code %d disposition %q, want %s", c.query, w.Code, w.Header().Get("Content-Disposition"), c.want)
		}
	}
}
