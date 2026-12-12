package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const l41Seed = `
UPDATE runs SET agent_status='working' WHERE id='r';
UPDATE bots SET kind='grok' WHERE id='b';
INSERT INTO projects (id,path,label,host,created_at) VALUES ('foreign','/foreign','foreign','local','t');
INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES
 ('peer','p','same-project','claude','h2','t'), ('foreign','foreign','other-project','claude','h3','t');
INSERT INTO attachments (id,bot_id,name,mime,size,local_path,agent_path,host,state,created_at) VALUES
 ('allowed','peer','image.png','image/png',1,'/cache/image.png','/agent/image.png','local','ready','t'),
 ('blocked','foreign','hidden.png','image/png',1,'/cache/hidden.png','/agent/hidden.png','local','ready','t');
`

func TestABusyPromptBindsOnlyItsProjectsAttachmentsAndRollsBackOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name, attachment, reason string
		status                   int
		failBind                 bool
	}{
		{name: "AnAttachmentFromTheSameProjectIsBound", attachment: "allowed", status: http.StatusOK},
		{name: "AnAttachmentFromAnotherProjectIsRefused", attachment: "blocked", status: http.StatusBadRequest, reason: "unknown attachment"},
		{name: "AFailedBindingRollsBackTheTurnAndMessage", attachment: "allowed", status: http.StatusBadGateway, reason: "injected bind failure", failBind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := l12Core(t, l41Seed)
			if tc.failBind {
				l12DDL(t, w.core, "CREATE TRIGGER refuse_busy_queue_attachment BEFORE UPDATE OF message_id ON attachments BEGIN SELECT RAISE(ABORT, 'injected bind failure'); END")
			}
			t.Setenv(deps.P2GroupsEnv, "core")
			deps.Configure(deps.Deps{DB: w.conn, UIToken: auth.Fixed("attachment-test-token"), Standalone: true,
				Upstream: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
					t.Errorf("unexpected upstream request %s %s", r.Method, r.URL.Path)
					rw.WriteHeader(http.StatusTeapot)
				})})
			t.Cleanup(deps.Reset)
			req := httptest.NewRequest(http.MethodPost, "/api/bots/b/prompt", strings.NewReader(
				`{"text":"look at this","client_request_id":"busy-queue","queue_if_busy":true,"attachments":["`+tc.attachment+`"]}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-AM-Token", "attachment-test-token")
			rec := httptest.NewRecorder()
			routes.Handler(http.NotFoundHandler()).ServeHTTP(rec, req)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != tc.status {
				t.Fatalf("prompt returned %d %s, want %d", rec.Code, rec.Body, tc.status)
			}
			if tc.status == http.StatusOK {
				if body["delivery"] != "queued" {
					t.Fatalf("prompt result = %v", body)
				}
				l12Want(t, "queued turn", l12Rows(t, w.core, "SELECT status||'/'||awaits_idle FROM turns WHERE client_request_id='busy-queue'"), "queued/1")
				l12Want(t, "bound file", l12Rows(t, w.core, "SELECT a.id||':'||json_extract(m.attachments_json,'$[0].path') FROM attachments a JOIN messages m ON m.id=a.message_id WHERE m.content='look at this'"), "allowed:/agent/image.png")
			} else {
				if detail, _ := body["message"].(string); !strings.Contains(detail, tc.reason) {
					t.Fatalf("prompt error = %v, want %s", body, tc.reason)
				}
				l12Want(t, "queued turns", l12Rows(t, w.core, "SELECT id FROM turns WHERE client_request_id='busy-queue'"))
				l12Want(t, "user messages", l12Rows(t, w.core, "SELECT id FROM messages WHERE content='look at this'"))
				l12Want(t, "bound attachments", l12Rows(t, w.core, "SELECT id FROM attachments WHERE message_id IS NOT NULL"))
			}
			w.pane.edit(func(p *l12Pane) {
				l12Want(t, "pane text", p.typed)
				l12Want(t, "pane keys", p.keyed)
			})
		})
	}
}
