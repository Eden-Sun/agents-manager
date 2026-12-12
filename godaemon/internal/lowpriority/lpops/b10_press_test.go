package lpops

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
)

type sendChangesScreenState struct {
	*fakes
	beforeSend func(string)
}

func (s sendChangesScreenState) LowPriority(ctx context.Context, bot string) (prompt.LoginOut, error) {
	s.beforeSend(bot)
	return s.fakes.LowPriority(ctx, bot)
}

func TestTheLowPriorityActionIsDecidedBeforeTheCommandIsSent(t *testing.T) {
	const bot = "lp-decide"
	o, f, clock := env(t, bot, "")
	t.Cleanup(func() { lowpriority.MarkStopped(bot) })
	o.d.Sender = sendChangesScreenState{f, func(id string) {
		lowpriority.MarkStarted(id, nil, clock.Now())
	}}
	act, run, err := o.Press(t.Context(), db.Bot{ID: bot})
	if err != nil || act != lowpriority.Start || run != "r-"+bot ||
		!lowpriority.StateOf(bot).Active || !slices.Equal(f.sends, []string{bot}) || len(f.spawned) != 1 {
		t.Fatalf("action=%v run=%q err=%v active=%v sends=%v observers=%d", act, run, err,
			lowpriority.StateOf(bot).Active, f.sends, len(f.spawned))
	}
}

type missingLowPriorityClient struct {
	*fakes
	err  error
	runs []string
}

func (m *missingLowPriorityClient) ClientForRun(_ context.Context, run db.Run) (prompt.Client, error) {
	m.runs = append(m.runs, run.ID)
	return nil, m.err
}

func TestLowPriorityObservationReturnsTheHerdrClientErrorWithoutReading(t *testing.T) {
	const bot = "lp-no-client"
	o, f, _ := env(t, bot, `INSERT INTO runs (id,bot_id,state,agent_status,pane_id,started_at)
VALUES ('r','lp-no-client','running','idle','pane','t');`)
	m := &missingLowPriorityClient{fakes: f, err: errors.New("herdr unavailable")}
	o.d.Runs = m
	if err := o.observeNow(t.Context(), bot); !errors.Is(err, m.err) ||
		!slices.Equal(m.runs, []string{"r"}) || len(f.client.readLog()) != 0 || len(f.sends) != 0 {
		t.Fatalf("error=%v requested runs=%v reads=%v sends=%v", err, m.runs, f.client.readLog(), f.sends)
	}
}
