package aiapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/review"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/patrol"
)

const reviewSeed = `
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/fake','fake','local','t');
INSERT INTO bots(id,project_id,name,kind,args_json,autostart,inject_hooks,hook_token,managed_by,created_at)
VALUES('reviewer','p1','Reviewer','claude','[]',0,1,'fake','child','t');
INSERT INTO supervisor_assignments(id,supervisor_id,target_bot_id,client_request_id,text,status,created_at,updated_at,followup_assignment_id,result)
VALUES('head','AGM','reviewer','agm-herdr-update-0.9.3','task','superseded','t','t','leaf',NULL),
('leaf','AGM','reviewer','agm-herdr-update-0.9.3-f1','task','completed','t','t',NULL,'bot answer');`

func reviewRig(t *testing.T, seed string) (*triageRig, *portstest.FakeClock) {
	t.Helper()
	g := newTriageRig(t, seed)
	t.Setenv("AGM_RELEASE_BOT", "reviewer")
	clock := portstest.NewFakeClock(1767225600000)
	g.rt.Review.Service = &review.Service{DataDir: t.TempDir(), Files: localfs.New(), Clock: clock, Config: func(context.Context) review.Config { return review.Config{} }}
	g.rt.Review.Assign = func(context.Context, patrol.AssignRequest) (map[string]any, error) {
		t.Fatal("unexpected dispatch")
		return nil, nil
	}
	return g, clock
}

func checkReviewDuplicate(t *testing.T, g *triageRig, state, id string) {
	t.Helper()
	w := g.post(t, `{"kind":"herdr","to":"0.9.3"}`)
	var out struct {
		Duplicate bool
		Review    reviewState
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || !out.Duplicate || out.Review.State != state || text(out.Review.AssignmentID) != id || state == "done" && text(out.Review.Result) != "bot answer" {
		t.Fatalf("expected duplicate %s %q, got %d %s", state, id, w.Code, w.Body)
	}
}

func TestAnUnreadableReviewOrItsContinuationBlocksDispatchUntilTheSameAssignmentCanBeReturned(t *testing.T) {
	for _, id := range []string{"head", "leaf"} {
		t.Run(id, func(t *testing.T) {
			g, _ := reviewRig(t, reviewSeed)
			set := func(value any) {
				t.Helper()
				if err := g.store.Write(t.Context(), func(q db.CoreConn) error {
					_, err := q.ExecContext(t.Context(), "UPDATE supervisor_assignments SET attempts=? WHERE id=?", value, id)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			set("unreadable")
			w := g.post(t, `{"kind":"herdr","to":"0.9.3"}`)
			if w.Code != 502 {
				t.Fatalf("expected upstream failure, got %d %s", w.Code, w.Body)
			}
			set(0)
			checkReviewDuplicate(t, g, "done", "leaf")
		})
	}
}

func TestReviewPrefersTriageThenLiveAnalysisThenAnExistingBotAnswer(t *testing.T) {
	g, clock := reviewRig(t, reviewSeed+seedTriage("0.9.3", "pending", ""))
	v := g.rt.Review
	for _, kind := range []string{"codex", "herdr"} {
		if err := review.Save(t.Context(), v.Service.Files, v.Service.DataDir, review.Record{Kind: kind, Version: "0.9.3", Status: "pending", AskedAt: clock.Now().Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
	}
	state, err := getReview(g.rt, httptest.NewRequestWithContext(t.Context(), "GET", "/api/claude-update/review?kind=codex&to=0.9.3", nil))
	if err != nil {
		t.Fatal(err)
	}
	if s := state["review"].(*reviewState); s.State != "pending" || s.Source != nil {
		t.Fatalf("triage should win: %+v", s)
	}
	clock.Advance(900 * time.Second)
	checkReviewDuplicate(t, g, "pending", "")
	clock.Advance(time.Second)
	checkReviewDuplicate(t, g, "done", "leaf")
}

func TestAReviewAlreadyInTheCoordinatorsInboxIsADuplicateBeforeAssignment(t *testing.T) {
	g, _ := reviewRig(t, reviewSeed+`
DELETE FROM supervisor_assignments;
INSERT INTO supervisor_inbox(id,supervisor_id,event_key,kind,created_at,updated_at)
VALUES('kick','AGM','kick:crid:agm-herdr-update-0.9.3','bot_request','t','t');`)
	checkReviewDuplicate(t, g, "pending", "kick")
}
