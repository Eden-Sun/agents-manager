//go:build unix

package portal

import (
	"fmt"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

func symlink(target, link string) error { return os.Symlink(target, link) }

func TestAnExistingLocalAttachmentIsAcceptedAndListed(t *testing.T) {
	e := newEnv(t)
	_, token := e.shareBot("att", core.ProfileRestricted)
	name := "01ARZ3NDEKTSV4RRFFQ69G5FAV-a.txt"
	if err := writeFile(e.root+"/att/inbox/"+name, "x"); err != nil {
		t.Fatal(err)
	}
	if r, out := e.post("/s/"+token+"/api/messages", map[string]any{"text": "", "client_request_id": "c1", "attachments": []string{name}}); r.StatusCode != 200 {
		t.Fatalf("%d %v", r.StatusCode, out)
	}
	m := listMsgs(t, e, token)["messages"].([]any)[0].(map[string]any)
	if m["text"] != "" || fmt.Sprint(m["attachments"]) != "[map[name:a.txt]]" {
		t.Fatal(m)
	}
	if err := symlink(e.root+"/att/inbox/"+name, e.root+"/att/inbox/01ARZ3NDEKTSV4RRFFQ69G5FAW-link.txt"); err != nil {
		t.Fatal(err)
	}
	e.fake.sent = nil
	if r, out := e.post("/s/"+token+"/api/messages", map[string]any{"text": "x", "client_request_id": "c2", "attachments": []string{"01ARZ3NDEKTSV4RRFFQ69G5FAW-link.txt"}}); r.StatusCode != 400 || out["reason"] != "unknown_attachment" {
		t.Fatalf("a symlinked inbox entry is not an attachment: %d %v", r.StatusCode, out)
	}
}
