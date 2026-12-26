package backgroundhook

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	Grace                 = 60 * time.Second
	maxListed             = 20
	clipChars             = 200
	artifactWatcherPrefix = "live updates for artifact "
)

type Task struct {
	ID          string
	Kind        string
	Status      string
	Description string
	Command     *string
}

type Cron struct {
	ID        string
	Schedule  string
	Recurring bool
	Prompt    string
}

type Reported struct {
	Tasks []Task
	Crons []Cron
}

type Snapshot struct {
	At       ports.MonoTime
	Reported Reported
	Services *uint32
	seq      uint64
}

func text(o map[string]any, key string) (string, bool) {
	s, ok := o[key].(string)
	return s, ok
}

func isArtifactWatcher(t Task) bool {
	return t.Kind == "monitor" && strings.HasPrefix(t.Description, artifactWatcherPrefix)
}

func Parse(payload any) (Reported, bool) {
	root, _ := payload.(map[string]any)
	list, ok := root["background_tasks"].([]any)
	if !ok {
		return Reported{}, false
	}
	r := Reported{Tasks: []Task{}, Crons: []Cron{}}
	for _, item := range list {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		task := Task{Kind: "unknown"}
		task.ID, _ = text(t, "id")
		if kind, ok := text(t, "type"); ok && kind != "" {
			task.Kind = kind
		}
		task.Status, _ = text(t, "status")
		task.Description, _ = text(t, "description")
		if command, ok := text(t, "command"); ok {
			task.Command = &command
		}
		if isArtifactWatcher(task) {
			continue
		}
		r.Tasks = append(r.Tasks, task)
	}
	crons, _ := root["session_crons"].([]any)
	for _, item := range crons {
		c, ok := item.(map[string]any)
		if !ok {
			continue
		}
		cron := Cron{}
		cron.ID, _ = text(c, "id")
		cron.Schedule, _ = text(c, "schedule")
		cron.Recurring, _ = c["recurring"].(bool)
		cron.Prompt, _ = text(c, "prompt")
		r.Crons = append(r.Crons, cron)
	}
	return r, true
}

func (r Reported) Shells() uint32 {
	var n uint32
	for _, t := range r.Tasks {
		if t.Kind == "shell" {
			n++
		}
	}
	return n
}

func (r Reported) equal(o Reported) bool {
	return slices.EqualFunc(r.Tasks, o.Tasks, func(a, b Task) bool {
		return a.ID == b.ID && a.Kind == b.Kind && a.Status == b.Status && a.Description == b.Description &&
			(a.Command == nil) == (b.Command == nil) && (a.Command == nil || *a.Command == *b.Command)
	}) && slices.Equal(r.Crons, o.Crons)
}

func (s Snapshot) Jobs() uint32 {
	shells := s.Reported.Shells()
	others := uint32(len(s.Reported.Tasks)) - shells
	var services uint32
	if s.Services != nil {
		services = *s.Services
	}
	if services >= shells {
		return others
	}
	return others + shells - services
}

func clip(s string) string {
	r := []rune(s)
	if len(r) <= clipChars {
		return s
	}
	return string(r[:clipChars]) + "…"
}

type Snapshots struct {
	mu    sync.Mutex
	clock ports.Clock
	runs  map[string]Snapshot
	seq   uint64
}

func New(clock ports.Clock) *Snapshots {
	return &Snapshots{clock: clock, runs: map[string]Snapshot{}}
}

func (s *Snapshots) Reconcile(runID string, screen uint32) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, ok := s.runs[runID]
	if !ok {
		return screen
	}
	if s.clock.Since(snap.At) < Grace {
		return snap.Jobs()
	}
	delete(s.runs, runID)
	return screen
}

func (s *Snapshots) HookJobs(runID string) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if snap, ok := s.runs[runID]; ok {
		return snap.Jobs()
	}
	return 0
}

func (s *Snapshots) HookDetails(runID string) (any, any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, ok := s.runs[runID]
	if !ok {
		return nil, nil
	}
	tasks := []any{}
	for i, t := range snap.Reported.Tasks {
		if i == maxListed {
			break
		}
		o := map[string]any{"id": t.ID, "type": t.Kind, "status": t.Status, "description": clip(t.Description)}
		if t.Command != nil {
			o["command"] = clip(*t.Command)
		}
		tasks = append(tasks, o)
	}
	crons := []any{}
	for i, c := range snap.Reported.Crons {
		if i == maxListed {
			break
		}
		crons = append(crons, map[string]any{"id": c.ID, "schedule": c.Schedule, "recurring": c.Recurring, "prompt": clip(c.Prompt)})
	}
	return tasks, crons
}

func (s *Snapshots) RetainRuns(active []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.runs {
		if !slices.Contains(active, id) {
			delete(s.runs, id)
		}
	}
}

type Deps struct {
	Snapshots *Snapshots
	Counts    *lcaux.BackgroundCounts
	Status    func(ctx context.Context, bot ports.BotID)
	Services  func(ctx context.Context, run db.Run, pane string) uint32
	Tasks     ports.BgTasks
}

type Hook struct{ d Deps }

func NewHook(d Deps) *Hook { return &Hook{d: d} }

func (h *Hook) BackgroundStop(ctx context.Context, run db.Run, payload any) {
	h.OnStop(ctx, run, payload)
}

func (h *Hook) OnStop(ctx context.Context, run db.Run, payload any) {
	reported, ok := Parse(payload)
	if !ok {
		return
	}
	s := h.d.Snapshots
	s.mu.Lock()
	s.seq++
	snap := Snapshot{At: s.clock.MonoNow(), Reported: reported, seq: s.seq}
	n, hadShells := snap.Jobs(), reported.Shells() > 0
	counted := h.d.Counts.Record(run.ID, n)
	before, had := s.runs[run.ID]
	s.runs[run.ID] = snap
	s.mu.Unlock()
	if counted || !had || !before.Reported.equal(reported) {
		slog.Info("background jobs changed", "run", run.ID, "bot", run.BotID, "background_jobs", n, "source", "hook")
		h.d.Status(ctx, ports.BotID(run.BotID))
	}
	if hadShells {
		seq := snap.seq
		h.d.Tasks.Go(context.WithoutCancel(ctx), "background-hook-services", func(ctx context.Context) {
			h.refineServices(ctx, run, seq)
		})
	}
}

func (h *Hook) refineServices(ctx context.Context, run db.Run, seq uint64) {
	if run.PaneID == nil {
		return
	}
	services := h.d.Services(ctx, run, *run.PaneID)
	s := h.d.Snapshots
	s.mu.Lock()
	snap, ok := s.runs[run.ID]
	if !ok || snap.seq != seq {
		s.mu.Unlock()
		return
	}
	snap.Services = &services
	s.runs[run.ID] = snap
	n := snap.Jobs()
	s.mu.Unlock()
	if h.d.Counts.Record(run.ID, n) {
		slog.Info("background jobs changed (resident services deducted)", "run", run.ID, "bot", run.BotID, "background_jobs", n, "services", services)
		h.d.Status(ctx, ports.BotID(run.BotID))
	}
}
