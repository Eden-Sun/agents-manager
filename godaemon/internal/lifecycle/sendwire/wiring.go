package sendwire

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keepwarm"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agyinsert"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/composerdraft"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/dangerousrm"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/deferredlive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lateproof"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/ledgeringest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/livedebt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/owed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/resumegate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/trust"
)

type Env struct {
	RT       *ports.RuntimeSet
	Store    *db.CoreStore
	BootID   string
	Events   prompt.Emitter
	Holds    *intents.Holds
	Cache    *cacheclock.Clock
	Late     *lateproof.Service
	KeepWarm func() prompt.KeepWarm
	Ext      func() Ext
	Fast     bool
}

type Wiring struct {
	env  Env
	memo *typedMemo

	pace live.Pace

	Delivery  delivery.Services
	Late      *lateproof.Service
	Owed      *owed.Service
	Draft     composerdraft.Service
	Held      *agyinsert.Held
	AgyInsert *agyinsert.Inserter

	Queue   *queue.Service
	SendNow queue.SendNow
	Panes   queue.QueuedPane

	Prompts      *prompt.Prompts
	Resume       *prompt.ResumeMenu
	Guards       *prompt.Guards
	Nudger       *prompt.Nudger
	LiveWindows  *prompt.LiveApplyWindows
	LiveDebt     *livedebt.Service
	ResumeGate   *resumegate.Service
	DangerousRm  *dangerousrm.Service
	Ledger       *ledgeringest.Service
	Trust        *trust.Service
	Deferred     *deferredlive.Service
	Slash        *prompt.Slash
	Busy         *prompt.BusySender
	Steerer      *prompt.Steerer
	Orchestrator *prompt.Orchestrator
	DraftSubmit  *prompt.DraftSubmitter

	Windows  *keepwarm.Windows
	Cache    *cacheclock.Clock
	KeepWarm *keepwarm.Service
	Runner   *keepwarm.Runner

	TurnControl ports.TurnControl
	TurnClose   ports.TurnCloseServices
	Status      turnclose.StatusEmitter
}

func (w *Wiring) ext() Ext {
	if w.env.Ext == nil {
		return Ext{}
	}
	return w.env.Ext()
}

func (w *Wiring) Missing() []string { return w.ext().Missing() }

func (w *Wiring) PaneTypedMemo() *typedMemo { return w.memo }

func Build(env Env) (*Wiring, error) {
	if env.RT == nil || env.Store == nil || env.BootID == "" || env.Events == nil || env.Holds == nil {
		return nil, errors.New("sendwire.Build：RT、Store、BootID、Events、Holds 必填")
	}
	rt := env.RT
	if rt.Clock == nil || rt.BotLock == nil || rt.BgTasks == nil || rt.LocalFS == nil || rt.DBContext == nil || rt.RuntimeMeta == nil {
		return nil, errors.New("sendwire.Build：RuntimeSet 的 Clock、BotLock、BgTasks、LocalFS、DBContext、RuntimeMeta 必填")
	}
	w := &Wiring{env: env, memo: &typedMemo{runs: map[ports.RunID]struct{}{}}, pace: live.DefaultPace()}
	var err error
	hosts, runs, msgs := promptHosts{w}, promptRuns{w}, messageBridge{w}
	maint, bridge := maintenance{w}, stopBridge{w}

	if w.Resume, err = prompt.NewResumeMenu(prompt.ResumeMenuDeps{Store: env.Store, Clock: rt.Clock, Hosts: hosts, Runs: runs, Fast: env.Fast}); err != nil {
		return nil, err
	}
	w.Held = agyinsert.NewHeld()
	if w.AgyInsert, err = agyinsert.NewInserter(agyinsert.Deps{
		Store: env.Store, Clock: rt.Clock, Held: w.Held, Busy: agyBusy{w}, Host: agyInsertHost{w},
		AgyDialog: agyScreen{w}.BlockingDialog, Recognizers: w.recognizers(),
	}); err != nil {
		return nil, err
	}
	w.Late = env.Late
	if w.Late == nil {
		w.Late = lateproof.New(lateproof.Deps{Store: env.Store, Clock: rt.Clock, Tasks: rt.BgTasks, Host: lateHost{w}})
	}
	w.Delivery = delivery.Services{
		Clock: rt.Clock, Files: rt.LocalFS, Host: deliveryHost{w}, DeadPanes: deadPanes{}, AgyScreen: agyScreen{w},
		AgyInsert: w.AgyInsert, Resume: deliveryResume{w}, CwdPrompt: cwdPrompt{w}, Notices: codexNotices{w},
		Marker: paneMarker{w}, Guard: promptGuard{w}, AgyState: w.AgyInsert, Late: lateBridge{w}, History: codexHistory{w},
		Store: env.Store,
	}
	if w.Prompts, err = prompt.NewPrompts(prompt.StoreDeps{
		Store: env.Store, Clock: rt.Clock, Tasks: rt.BgTasks, Emit: env.Events, Turns: msgs, Owed: lazyOwed{w}, Images: agyImages{w}, Fast: env.Fast,
	}); err != nil {
		return nil, err
	}
	if w.Queue, err = queue.New(queue.Deps{
		Store: env.Store, Locks: rt.BotLock, Clock: rt.Clock, Tasks: rt.BgTasks, BootID: env.BootID,
		Messages: msgs, Status: msgs, Maintenance: maint, Gates: queueGates{w}, Delivery: queueDelivery{w},
		Owed: lazyOwed{w}, After: afterDelivery{w}, Runs: runHooks{w}, Quota: quotaHold{w},
	}); err != nil {
		return nil, err
	}
	w.Panes = queueDelivery{w}
	if w.Owed, err = owed.New(owed.Deps{
		Store: env.Store, Locks: rt.BotLock, Clock: rt.Clock, Tasks: rt.BgTasks,
		Marker: owedMarker{w}, LateProof: w.Late, Queue: w.Queue, Events: msgs,
	}); err != nil {
		return nil, err
	}
	if w.Guards, err = prompt.NewGuards(prompt.GuardDeps{
		Store: env.Store, Clock: rt.Clock, Hosts: hosts, Runs: runs, Resume: w.Resume, Notes: msgs,
		DangerousRm: dangerousRm{w}, Agy: agyDialogs{w}, Grok: grokTrust{w}, CwdPrompt: cwdPrompt{w},
		Codex: codexScreens{w}, Composer: w.Delivery, Fast: env.Fast,
	}); err != nil {
		return nil, err
	}
	w.Draft = composerdraft.Service{
		Store: env.Store, Files: rt.LocalFS, Clock: rt.Clock, Host: deliveryHost{w}, Dialogs: agyDialogs{w}, Recognizers: w.recognizers(),
	}
	if w.Nudger, err = prompt.NewNudger(prompt.NudgeDeps{
		Store: env.Store, Clock: rt.Clock, Locks: rt.BotLock, Tasks: rt.BgTasks, Files: rt.LocalFS,
		Grace: bridge, Services: nudgeServices{w}, Revoker: w.Queue,
	}); err != nil {
		return nil, err
	}
	w.LiveWindows = prompt.NewLiveApplyWindows(rt.Clock)
	if w.Trust, err = trust.New(trust.Deps{LocalFS: rt.LocalFS, HostExec: rt.HostExec, Hosts: grokTrust{w}, IdentityEnv: grokTrust{w}.identityEnv, LocalHome: os.UserHomeDir, Clock: rt.Clock}); err != nil {
		return nil, err
	}
	if w.Ledger, err = ledgeringest.New(ledgeringest.Deps{Store: env.Store, Events: env.Events, AutoIngest: w.ledgerAutoIngest}); err != nil {
		return nil, err
	}
	if w.DangerousRm, err = dangerousrm.New(dangerousrm.Deps{Store: env.Store, Messages: msgs, Status: msgs, Flush: dangerousRm{w}}); err != nil {
		return nil, err
	}
	if w.ResumeGate, err = resumegate.New(resumegate.Deps{Store: env.Store, Clock: rt.Clock, Messages: msgs}); err != nil {
		return nil, err
	}
	if w.LiveDebt, err = livedebt.New(livedebt.Deps{Store: env.Store, Clock: rt.Clock, Tasks: rt.BgTasks, Status: msgs, Fast: env.Fast}); err != nil {
		return nil, err
	}
	if w.Slash, err = prompt.NewSlash(prompt.SlashDeps{
		Store: env.Store, Locks: rt.BotLock, Clock: rt.Clock, Runs: runs, Targets: runs, Memo: lazyMemo{w}, Messages: msgs,
		Codex: codexLive{w}, Debt: w.LiveDebt, Status: msgs, Interrupt: bridge, Maintenance: maint, Agy: agyServices{w},
		API: apiBots{w}, Progress: watchers{w}, Windows: w.LiveWindows, Fast: env.Fast,
	}); err != nil {
		return nil, err
	}
	if w.Deferred, err = deferredlive.New(deferredlive.Deps{Apply: w.Slash, Events: env.Events, Clock: rt.Clock, Tasks: rt.BgTasks}); err != nil {
		return nil, err
	}
	if w.Busy, err = prompt.NewBusySender(prompt.BusySendDeps{
		Store: env.Store, Prompts: w.Prompts, Ledger: w.Ledger, Attach: attachments{w}, Owned: ownership{w},
	}); err != nil {
		return nil, err
	}
	w.SendNow = queue.SendNow{Services: sendNowServices{w}, Interruption: bridge}
	if w.Steerer, err = prompt.NewSteerer(prompt.SteerDeps{
		Store: env.Store, Delivery: deliveryExec{w}, ClaudeSteer: w.SendNow, Draft: composerDraft{w}, Supplements: w.Slash, Attach: attachments{w},
	}); err != nil {
		return nil, err
	}
	w.Windows = keepwarm.NewWindows(rt.Clock)
	w.Cache = env.Cache
	if w.Cache == nil {
		w.Cache = cacheclock.New(w.Windows, rt.Clock)
	}
	w.TurnControl, w.TurnClose, w.Status = turnControl{w}, turnClose{w}, statusEmitter{w}
	w.KeepWarm = keepwarm.New(keepwarm.Deps{
		DB: rt.DBContext, Turns: w.TurnControl, Messages: systemMessages{w}, Events: eventSink{w}, Clock: rt.Clock,
		Windows: w.Windows, Ledger: w.Cache,
	})
	w.Runner = keepwarm.NewRunner(rt.Clock, rt.BgTasks, rt.RuntimeMeta.Shutdown(), w.KeepWarm.Sweep)
	if w.Orchestrator, err = prompt.NewOrchestrator(prompt.OrchestratorDeps{
		Store: env.Store, Locks: rt.BotLock, Runs: runs, Prompts: w.Prompts, Guards: w.Guards, Resume: w.Resume,
		Maintenance: maint, Owed: w.Owed, Interrupt: bridge, API: apiBots{w}, Ledger: w.Ledger, Shares: shares{w},
		Handoffs: handoffs{w}, Wake: idleWake{w}, Attach: attachments{w}, Reply: replyComposer{w}, AgyInsert: w.AgyInsert,
		KeepWarm: keepWarmNote{w}, Busy: w.Busy, Flush: w.Queue, SendNowCfg: sendNowConfig{w}, AgyBusy: agyBusy{w},
		ResumeGate: w.ResumeGate, Grace: bridge, Draft: composerDraft{w}, Steer: w.Steerer, Delivery: deliveryExec{w},
		SendNow: w.SendNow, Watch: watchers{w}, Images: agyImages{w},
	}); err != nil {
		return nil, err
	}
	if w.DraftSubmit, err = prompt.NewDraftSubmitter(w.Orchestrator, prompt.DraftSubmitDeps{Draft: w.Draft, Panes: draftPanes{}, Memo: lazyMemo{w}}); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *Wiring) RunKeepWarm(ctx context.Context) {
	tick := time.NewTicker(keepwarm.TickEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			w.Runner.Tick(ctx)
		}
	}
}

func (w *Wiring) RetainRuns(active []ports.RunID) {
	w.memo.RetainRuns(active)
	w.Held.RetainRuns(active)
	w.Windows.RetainRuns(active)
}

func (w *Wiring) RetainBots(live []ports.BotID) {
	w.Owed.RetainBots(live)
	w.Nudger.RetainBots(live)
	w.Deferred.RetainBots(live)
}
