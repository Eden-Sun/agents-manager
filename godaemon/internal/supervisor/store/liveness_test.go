package store

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestManagerLivenessFollowsTheRustOrder(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, state, agent string
		inFlight           bool
		want               string
	}{
		{"no run", "", "", false, "stopped"},
		{"starting", "starting", "idle", false, "starting"},
		{"stopping", "stopping", "idle", false, "stopped"},
		{"working", "running", "working", false, "busy"},
		{"blocked", "running", "blocked", false, "busy"},
		{"in flight", "running", "idle", true, "busy"},
		{"starting with a turn", "starting", "idle", true, "starting"},
		{"idle", "running", "idle", false, "idle"},
		{"unknown", "running", "unknown", false, "idle"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, now := livenessStore(t, "m")
			if c.state != "" {
				execStore(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r','m',?,?,?)", c.state, c.agent, now)
			}
			execStore(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at,ended_at) VALUES ('old','m','exited','idle',?,?)", now, now)
			if c.inFlight {
				execStore(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('c','m',?)", now)
				execStore(t, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,created_at) VALUES ('t','c','r','web','in_flight',?)", now)
			}
			got, err := ManagerLiveness(context.Background(), s, "m")
			if err != nil || got != c.want {
				t.Fatalf("got %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

func TestManagerLivenessOnlyLooksAtThatBot(t *testing.T) {
	t.Parallel()
	s, now := livenessStore(t, "m", "other")
	execStore(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r','other','running','idle',?)", now)
	execStore(t, s, "INSERT INTO conversations (id,bot_id,created_at) VALUES ('c','other',?)", now)
	execStore(t, s, "INSERT INTO turns (id,conversation_id,run_id,origin,status,created_at) VALUES ('t','c','r','web','in_flight',?)", now)
	execStore(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r2','m','running','idle',?)", now)
	if got, err := ManagerLiveness(context.Background(), s, "m"); err != nil || got != "idle" {
		t.Fatalf("another run's turn made it %q, %v", got, err)
	}
}

func TestManagerLivenessReportsAReadFailure(t *testing.T) {
	t.Parallel()
	s, now := livenessStore(t, "m")
	execStore(t, s, "INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES ('r','m','running','idle',?)", now)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := ManagerLiveness(ctx, s, "m"); err == nil || got != "" {
		t.Fatalf("a failed read must be an error, got %q", got)
	}
}

func livenessStore(t *testing.T, bots ...string) (*db.CoreStore, string) {
	t.Helper()
	s := shadowStore(t, "")
	now := db.Now()
	execStore(t, s, "INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp','p',?)", now)
	for _, b := range bots {
		execStore(t, s, "INSERT INTO bots (id,project_id,name,kind,identity,hook_token,created_at) VALUES (?,'p',?,'claude','cc0',?,?)", b, b, "tok-"+b, now)
	}
	return s, now
}
