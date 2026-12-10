package events

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
)

const statusRepairEvery = 15 * time.Second

type repairEntry struct {
	runID *string
	since time.Time
	gen   uint64
}

type StatusPath struct {
	d       StatusDeps
	replays []time.Duration
	every   time.Duration

	mu       sync.Mutex
	repairs  map[PaneKey]repairEntry
	nextGen  uint64
	afterRun func(PaneKey)
}

func NewStatusPath(d StatusDeps) (*StatusPath, error) {
	switch {
	case d.Registry == nil:
		return nil, errors.New("status path: registry is required")
	case d.Store == nil:
		return nil, errors.New("status path: store is required")
	case d.Sessions == nil:
		return nil, errors.New("status path: sessions are required")
	case d.Tasks == nil:
		return nil, errors.New("status path: background tasks are required")
	}
	return &StatusPath{d: d, replays: messages.StatusReplayDelays(), every: statusRepairEvery, repairs: map[PaneKey]repairEntry{}}, nil
}

func (s *StatusPath) Status(ctx context.Context, host, session string, ev herdr.Event) {
	s.try(ctx, host, session, ev, 0, nil)
}

func agentStatusFromData(data map[string]any) string {
	raw, ok := data["agent_status"].(string)
	if !ok {
		return "unknown"
	}
	switch raw {
	case "done":
		return "idle"
	case "idle", "working", "blocked", "unknown":
		return raw
	default:
		return "unknown"
	}
}

func (s *StatusPath) try(ctx context.Context, host, session string, ev herdr.Event, attempt int, replay *uint64) {
	data := decodeData(ev)
	if messageName(ev) != "pane_agent_status_changed" {
		return
	}
	pane, ok := data["pane_id"].(string)
	if !ok {
		return
	}
	reported := agentStatusFromData(data)
	agent, agentIsString := data["agent"].(string)
	key := PaneKey{Host: host, Session: session, Pane: pane}
	var seq uint64
	if replay == nil {
		seq = s.d.Registry.NextStatusSeq(key)
	} else {
		seq = *replay
	}
	lock := s.d.Registry.PaneLock(key)
	lock.Lock()
	held := true
	release := func() {
		if held {
			held = false
			lock.Unlock()
		}
	}
	defer release()
	if replay != nil {
		if cur, ok := s.d.Registry.CurrentStatusSeq(key); !ok || cur != seq {
			return
		}
	}

	fallback, _ := s.d.Sessions.SessionFor(ctx, host)
	runs, err := s.d.Store.ActiveRunsForPane(ctx, host, pane, session, fallback)
	if err != nil {
		slog.Warn("could not look up the run for a pane status event; replaying it shortly", "host", host, "pane_id", pane, "status", reported, "error", err)
		s.markRepair(key, nil)
		release()
		s.replayLater(ctx, host, session, ev, key, seq, attempt)
		return
	}
	if len(runs) == 0 {
		s.clearRepair(key)
		return
	}
	run := runs[0]
	status := reported
	if reported == "unknown" && agent == "codex" && agentIsString && run.State != "starting" {
		status = "idle"
	}

	handedOff, err := s.d.Store.BotHandedOffTo(ctx, run.BotID)
	if err != nil {
		slog.Warn("could not tell whether a pane's project was handed off; replaying it shortly", "host", host, "pane_id", pane, "status", status, "error", err)
		s.markRepair(key, &run.ID)
		release()
		s.replayLater(ctx, host, session, ev, key, seq, attempt)
		return
	}
	if handedOff != nil {
		s.clearRepair(key)
		return
	}

	if s.d.DangerousRm == nil {
		s.markRepair(key, &run.ID)
		release()
		s.replayLater(ctx, host, session, ev, key, seq, attempt)
		return
	}

	if status == "working" && (!agentIsString || agent == "claude") {
		switch s.claudeReport(ctx, run) {
		case observed.ReportIdle:
			s.clearRepair(key)
			if attempt == 0 {
				release()
				s.replayLater(ctx, host, session, ev, key, seq, attempt)
			}
			return
		case observed.ReportUnknown:
			s.markRepair(key, &run.ID)
			release()
			s.replayLater(ctx, host, session, ev, key, seq, attempt)
			return
		case observed.NoReceipt, observed.ReportWorking:
		}
	}

	s.d.DangerousRm.OnHerdrStatus(run.ID)
	prev := run.AgentStatus
	if s.d.Observers != nil {
		s.d.Observers.ObserveAgentStatus(run.ID, status)
		s.d.Observers.ObserveIdleStatus(run.ID, status)
	}
	if prev != status {
		if err := s.d.Store.SetAgentStatus(ctx, run.ID, status); err != nil {
			slog.Warn("could not persist the agent status; replaying it shortly", "run", run.ID, "status", status, "error", err)
			s.markRepair(key, &run.ID)
			release()
			s.replayLater(ctx, host, session, ev, key, seq, attempt)
			return
		}
	}
	s.clearRepair(key)
	release()
	if s.d.Emitter != nil {
		s.d.Emitter.EmitBotStatus(ctx, run.BotID)
	}
	s.react(ctx, host, session, run, prev, status)
}

func (s *StatusPath) claudeReport(ctx context.Context, run db.Run) observed.Report {
	if s.d.Receipt == nil {
		return observed.ReportUnknown
	}
	report, err := s.d.Receipt.ClaudeWorkingReport(ctx, run)
	if err != nil {
		slog.Warn("claude working report failed; treating as unknown and replaying", "run", run.ID, "error", err)
		return observed.ReportUnknown
	}
	return report
}

func (s *StatusPath) replayLater(ctx context.Context, host, session string, ev herdr.Event, key PaneKey, seq uint64, attempt int) {
	if attempt >= len(s.replays) {
		slog.Warn("gave up replaying a pane status event; the status repair loop re-reads the pane", "host", host, "pane", key.Pane)
		return
	}
	wait := s.replays[attempt]
	s.d.Tasks.Go(context.WithoutCancel(ctx), "status replay", func(task context.Context) {
		if !sleep(task, wait) {
			return
		}
		if cur, ok := s.d.Registry.CurrentStatusSeq(key); !ok || cur != seq {
			return
		}
		replay := seq
		s.try(task, host, session, ev, attempt+1, &replay)
	})
}

func (s *StatusPath) markRepair(key PaneKey, runID *string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextGen++
	var id *string
	if runID != nil {
		v := *runID
		id = &v
	}
	s.repairs[key] = repairEntry{runID: id, since: time.Now(), gen: s.nextGen}
}

func (s *StatusPath) clearRepair(key PaneKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.repairs, key)
}

func (s *StatusPath) clearRepairIf(key PaneKey, gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.repairs[key]; ok && e.gen == gen {
		delete(s.repairs, key)
	}
}

func (s *StatusPath) repairSnapshot() map[PaneKey]repairEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[PaneKey]repairEntry, len(s.repairs))
	for k, v := range s.repairs {
		out[k] = v
	}
	return out
}

func (s *StatusPath) PendingRepairs() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.repairs)
}

func (s *StatusPath) RepairPending(ctx context.Context) int {
	for key, rep := range s.repairSnapshot() {
		fallback, _ := s.d.Sessions.SessionFor(ctx, key.Host)
		runs, err := s.d.Store.ActiveRunsForPane(ctx, key.Host, key.Pane, key.Session, fallback)
		if err != nil {
			slog.Debug("status repair: could not look up the pane's run; trying again", "pane_id", key.Pane, "error", err)
			continue
		}
		if s.afterRun != nil {
			s.afterRun(key)
		}
		stale := len(runs) == 0
		if rep.runID != nil && !stale {
			stale = runs[0].ID != *rep.runID
		}
		if stale {
			s.clearRepairIf(key, rep.gen)
			continue
		}
		run := runs[0]
		handedOff, err := s.d.Store.BotHandedOffTo(ctx, run.BotID)
		if err != nil {
			continue
		}
		if handedOff != nil {
			s.clearRepairIf(key, rep.gen)
			continue
		}
		client, ok := s.d.Sessions.Client(ctx, key.Host, key.Session)
		if !ok {
			continue
		}
		resyncPane(ctx, client, key, s)
	}
	return s.PendingRepairs()
}

func (s *StatusPath) RunRepairLoop(ctx context.Context) {
	for {
		if !sleep(ctx, s.every) {
			return
		}
		s.RepairPending(ctx)
	}
}
