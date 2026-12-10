package sendwire

import (
	"context"
	"log/slog"
)

const (
	LoopKeepWarm = "keep-warm"

	RecoverLiveDebtsOrder = 30
	RearmKeepWarmOrder    = 70
	RecoverLateProofOrder = 110
	RearmQueueOrder       = 115
)

type Loop struct {
	Name string
	Run  func(ctx context.Context)
}

type Step struct {
	Order int
	Name  string
	Run   func(ctx context.Context) error
}

func (w *Wiring) Loops() []Loop {
	return []Loop{
		{Name: LoopKeepWarm, Run: w.RunKeepWarm},
	}
}

func (w *Wiring) RecoverSteps() []Step {
	return []Step{
		{Order: RecoverLiveDebtsOrder, Name: "recover_live_apply_debts", Run: func(ctx context.Context) error {
			recover := w.ext().RecoverLiveDebts
			if recover == nil {
				slog.Warn("go-p3 送達接線：live apply debt 復原尚未接上，略過")
				return nil
			}
			return recover(ctx)
		}},
		{Order: RearmKeepWarmOrder, Name: "keepwarm rearm_windows", Run: func(ctx context.Context) error {
			_, err := w.KeepWarm.RearmWindows(ctx)
			return err
		}},
		{Order: RecoverLateProofOrder, Name: "lateproof recover", Run: func(ctx context.Context) error {
			_, err := w.Late.RecoverAtStartup(ctx)
			return err
		}},
		{Order: RearmQueueOrder, Name: "queue rearm_retries", Run: func(ctx context.Context) error {
			_, err := w.Queue.RearmRetries(ctx)
			return err
		}},
	}
}

const GapDeferredLive = "Queue.DeferredLive"

func (w *Wiring) NoteGap(name string) int64 {
	w.gapMu.Lock()
	defer w.gapMu.Unlock()
	if w.gaps == nil {
		w.gaps = map[string]int64{}
	}
	w.gaps[name]++
	return w.gaps[name]
}

func (w *Wiring) GapCalls(name string) int64 {
	w.gapMu.Lock()
	defer w.gapMu.Unlock()
	return w.gaps[name]
}
