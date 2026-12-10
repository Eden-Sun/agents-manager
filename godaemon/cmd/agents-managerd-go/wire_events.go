package main

import (
	"context"
	"net/http"
	"reflect"
	"sort"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ws"
)

const wsGroup = "ws"

type eventsInputs struct {
	BotStatus   func(ctx context.Context, bot ports.BotID) error
	TurnChanged func(ctx context.Context, turn ports.TurnID) error

	Sessions        events.Sessions
	HookProcessor   events.HookProcessor
	StatusProcessor events.StatusProcessor
	Receipt         events.ClaudeReceipt
	DangerousRm     events.DangerousRmStatus
	DangerousBlock  events.DangerousRmBlocked
	Observers       events.StatusObservers
	Stall           events.StallCanceller
	Nudge           events.ResumeNudger
	Survey          events.SurveyDismisser
	CodexNotice     events.CodexNoticeCapture
	ChildAlerts     events.ChildAlerts
	CodexMigration  events.CodexMigration
	BlockedReasons  events.BlockedReasons
	CodexQuestions  events.CodexAsyncQuestions
	FalseBlocked    events.FalseBlockedSettler
	SessionPause    events.SessionPauser
	ExternalTurns   events.ExternalTurnBegin
	RemoteDrain     events.RemoteDrainer
	Fallback        events.FallbackTimers
	Prompt          events.PromptSuggestions
	Composer        events.ComposerDraftWatch
	Queue           events.QueueFlush
	Restart         events.UpdateRestarter
	Transcript      events.IdleTranscriptSync
	Exits           events.RunExiter
	Reconcile       events.HostReconciler
}

var pendingEventInputs = map[string]string{
	"BotStatus":       "地基缺口：emit_bot_status 投影（daemon/src/state.rs:719）尚無 Go 實作",
	"TurnChanged":     "W1D #2529（messages.Service.TurnChanged）",
	"Sessions":        "W6 #2525（各主機 herdr client、連線狀態）",
	"HookProcessor":   "W1C #2520（hookproc.Processor）",
	"StatusProcessor": "W1C #2520（hookproc.Processor）",
	"Receipt":         "W1C #2520（observed.Tracker）",
	"DangerousRm":     "W1C #2520（dangerous_rm 狀態）",
	"DangerousBlock":  "W1C #2520（dangerous_rm 擋下通知）",
	"Observers":       "W3 #2522（go/2480m idlesleep ObserveStatus）",
	"Stall":           "W1D #2529（poller 的 stall 計時）",
	"Nudge":           "W1B #2519（prompt 的 resume nudge）",
	"Survey":          "W1A #2518（tuiprompts 問卷）",
	"CodexNotice":     "W1B #2519（delivery.CodexNotices）",
	"ChildAlerts":     "W1A #2518（lcaux child alerts）",
	"CodexMigration":  "W1A #2518（codex model migration）",
	"BlockedReasons":  "W1A #2518（pending_question）",
	"CodexQuestions":  "W1A #2518（codex_async_question）",
	"FalseBlocked":    "W1C #2520（誤判 blocked 的收斂）",
	"SessionPause":    "W2 #2521（sessionpaused）",
	"ExternalTurns":   "W1C #2520（外部起的回合）",
	"RemoteDrain":     "W1D #2529（spoolreplay.Replayer）",
	"Fallback":        "W1D #2529（poller 的 fallback 計時）",
	"Prompt":          "W1B #2519（prompt suggestion）",
	"Composer":        "W1B #2519（go/2470c composerdraft）",
	"Queue":           "W1B #2519（queue.Service 的 flush／deferred live）",
	"Restart":         "W6 #2525（update restart 排程）",
	"Transcript":      "W1C #2520（閒置時同步 transcript）",
	"Exits":           "W1A #2518（runstate.Settler）",
	"Reconcile":       "W2 #2521（reconcile.Runner）",
}

type eventsWiring struct {
	in       eventsInputs
	sink     *eventbus.Sink
	turnBus  *eventbus.TurnBus
	turns    *eventbus.Turns
	registry *events.Registry
	ws       *ws.Handler
	runtime  *eventsRuntime
}

type eventsRuntime struct{}

type shadowSink struct{ *eventbus.Sink }

func (shadowSink) PortMode() ports.Mode { return ports.ModeReplay }

type shadowTurns struct{ *eventbus.Turns }

func (shadowTurns) PortMode() ports.Mode { return ports.ModeReplay }

func wireEventBus(c *core) error {
	c.events.sink = &eventbus.Sink{Bus: c.bus, BotStatus: func(ctx context.Context, bot ports.BotID) error {
		if f := c.events.in.BotStatus; f != nil {
			return f(ctx, bot)
		}
		return ports.NewPortError(ports.PortUnavailable, "bot status projection is not wired")
	}}
	c.events.turnBus = eventbus.NewTurnBus()
	c.events.turns = &eventbus.Turns{Bus: c.events.turnBus, DB: c.conn, Changed: func(ctx context.Context, turn ports.TurnID) error {
		if f := c.events.in.TurnChanged; f != nil {
			return f(ctx, turn)
		}
		return ports.NewPortError(ports.PortUnavailable, "turn projection is not wired")
	}}
	c.rt.EventSink = shadowSink{c.events.sink}
	c.rt.TurnEvents = shadowTurns{c.events.turns}
	c.events.registry = events.NewRegistry()
	return nil
}

func wireEvents(c *core) error {
	var token auth.Token
	if d := deps.Current(); d != nil {
		token = d.UIToken
	}
	handler, err := ws.New(ws.Options{Bus: c.bus, Background: c.state.Background, UIToken: token})
	if err != nil {
		return err
	}
	c.events.ws = handler
	return nil
}

func (w *eventsWiring) openInputs() []string {
	var open []string
	v := reflect.ValueOf(w.in)
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).IsNil() {
			open = append(open, v.Type().Field(i).Name)
		}
	}
	sort.Strings(open)
	return open
}

func (w *eventsWiring) inputProblems() []string {
	var problems []string
	open := map[string]bool{}
	for _, name := range w.openInputs() {
		open[name] = true
		if _, ok := pendingEventInputs[name]; !ok {
			problems = append(problems, "events.in."+name+" 是 nil，也沒登記在 pendingEventInputs")
		}
	}
	t := reflect.TypeOf(w.in)
	for name, owner := range pendingEventInputs {
		if _, ok := t.FieldByName(name); !ok {
			problems = append(problems, "pendingEventInputs 登記了不存在的欄位 "+name)
		} else if !open[name] {
			problems = append(problems, "events.in."+name+" 已接上，請把它從 pendingEventInputs 移除（原登記 "+owner+"）")
		}
	}
	return problems
}

var liveWS atomic.Pointer[ws.Handler]

func serveWS(w http.ResponseWriter, r *http.Request) {
	h := liveWS.Load()
	if h == nil || !deps.P2GroupEnabled(wsGroup) {
		deps.Proxy(w, r)
		return
	}
	h.ServeHTTP(w, r)
}

func init() {
	routes.Register(http.MethodGet, "/ws", http.HandlerFunc(serveWS))
}

func (c *core) publishWS() {
	liveWS.Store(c.events.ws)
	if deps.P2GroupEnabled(wsGroup) {
		deps.SetEmitter(&deps.Emitter{Local: func(ctx context.Context, kind string, payload any) error {
			return c.bus.Emit(ctx, kind, payload)
		}})
	}
}
