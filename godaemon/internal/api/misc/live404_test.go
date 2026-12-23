package misc

import (
	"net/http"
	"testing"
)

func TestAttachmentWithAnInvalidUTF8IDIsRefusedLikeAxumInsteadOfForwarded(t *testing.T) {
	f := setup(t, "")
	code, out, _ := f.doJSON(http.MethodGet, "/api/attachments/%ff", "")
	if code != http.StatusBadRequest || out["message"] != "Invalid URL: Invalid UTF-8 in `id`" || len(f.forwarded.Seen()) != 0 {
		t.Fatalf("code=%d out=%v forwarded=%v", code, out, f.forwarded.Seen())
	}
}
