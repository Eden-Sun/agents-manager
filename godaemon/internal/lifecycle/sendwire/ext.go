package sendwire

import (
	"context"
	"reflect"
	"sort"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type StopService interface {
	HoldOf(bot ports.BotID) (time.Time, bool)
	Hold(ctx context.Context, bot db.Bot, run db.Run, conversation string) (time.Duration, bool)
	SettleLocked(ctx context.Context, bot ports.BotID, evidence stop.Evidence) error
	Owes(bot ports.BotID, turn ports.TurnID) bool
	CloseTurn(ctx context.Context, bot ports.BotID, run ports.RunID, turn ports.TurnID, note string) error
	FailInFlightOrOwe(ctx context.Context, run ports.RunID, note string) error
	UnconfirmedSendNow(bot ports.BotID, run ports.RunID, turn ports.TurnID, proof stop.SentProof)
	SendNowInterrupted(ctx context.Context, bot ports.BotID, run ports.RunID, turn, next ports.TurnID) error
	OweDelivery(bot ports.BotID, next ports.TurnID, delivery *stop.DeliveryRecord, at string)
	StopBot(ctx context.Context, bot ports.BotID) (bool, error)
	InterruptTurn(ctx context.Context, botID ports.BotID, expect *ports.TurnID) error
}

type MessageService interface {
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	EmitTurn(ctx context.Context, turnID ports.TurnID)
	Insert(ctx context.Context, m messages.NewMessage) (db.Message, error)
	TurnChanged(ctx context.Context, turnID ports.TurnID) error
}

type ClaudeObserver interface {
	ClaudeWorkingReport(ctx context.Context, run db.Run) (observed.Report, error)
	IdleReceiptState(ctx context.Context, q db.CoreConn, run db.Run) (observed.Report, error)
}

type QuotaHold struct {
	TryLimitHitForBot func(ctx context.Context, bot db.Bot) (*quota.LimitHit, error)
	RunningModel      func(ctx context.Context, bot db.Bot) *string
	BillingIdentity   func(ctx context.Context, bot db.Bot) (*string, error)
	LimitClearedSince func(ctx context.Context, bot db.Bot, since time.Time) (bool, error)
	HostTarget        func(ctx context.Context, host ports.HostID) (string, bool)
	RestoreLimitHit   func(ctx context.Context, host ports.HostID, base string, hit quota.LimitHit) bool
	QuotaBaseForHost  func(ctx context.Context, host ports.HostID, kind string, identity *string) string
}

type Ext struct {
	Stop     StopService
	Messages MessageService
	AgyBusy  *agybusy.Tracker
	Observed ClaudeObserver

	StartBot func(ctx context.Context, bot ports.BotID) (ports.RunID, error)

	ArmProgress             func(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
	ArmStall                func(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
	NoteRunGone             func(ctx context.Context, bot ports.BotID, why string)
	ScheduleReconcileSettle func(run ports.RunID, stuck string)
	UnwatchRunPane          func(ctx context.Context, host ports.HostID, run db.Run)
	RunExited               func(run ports.RunID, reason string, proof queue.ExitProof)
	MarkComposerWarning     func(run ports.RunID) bool
	ClearComposerWarning    func(ctx context.Context, turn ports.TurnID)
	CollectHooks            func(ctx context.Context, bot ports.BotID) (bool, error)
	HasHookActivity         func(ctx context.Context, bot ports.BotID, since string, turn ports.TurnID) bool
	IsScreenBusy            func(text string) bool
	AgyLastWrite            func(ctx context.Context, run db.Run, host string) (int64, bool)

	ResumeGate        func(ctx context.Context, bot db.Bot, run db.Run, conv string) (expected string, left time.Duration, waiting bool)
	RelayQueueDenial  func(ctx context.Context, turn ports.TurnID) (*string, error)
	IdentityConfigDir func(ctx context.Context, host string, identity *string) (string, error)
	IdleWakeLocked    func(ctx context.Context, bot ports.BotID, why string) error
	RunIfCurrent      func(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)

	APINativePromptTTL func(ctx context.Context, bot ports.BotID, text, clientRequestID string, ttlSecs int64, attachmentIDs []string, replyJSON *string) (ports.PromptOut, error)
	APINativePrompt    func(ctx context.Context, bot ports.BotID, text, clientRequestID string) error

	Attachments      prompt.Attachments
	AttachTx         prompt.AttachTx
	ReplyCompose     func(text string, replyJSON *string) string
	IngestUserPrompt func(ctx context.Context, relay prompt.RelaySrc, bot ports.BotID, msgID, turnID, text string)
	OwnsBot          func(ctx context.Context, bot db.Bot) (bool, error)

	DangerousRmNotify func(ctx context.Context, run db.Run, rm tuiprompts.DangerousRm)
	GrokPretrust      func(ctx context.Context, bot db.Bot, host, cwd string) []string
	AgyDialog         func(screen string) (reason, label string, ok bool)
	AgyModelUnlisted  func(ctx context.Context, bot db.Bot, host, model string) bool
	AgyImagesBegin    func(ctx context.Context, bot ports.BotID, turn ports.TurnID, conv string) error

	Models             live.ModelList
	ObserveCodexScreen func(ctx context.Context, run db.Run, screen string)
	CodexNotices       delivery.CodexNotices
	CodexHistory       delivery.CodexHistory
	CodexHome          func(ctx context.Context, bot db.Bot) (string, bool)

	LocalTranscriptAllowed func(ctx context.Context, bot db.Bot, path string) bool
	CodexInstantInterrupt  func(ctx context.Context) bool
	AgySendNowSteer        func(ctx context.Context) bool

	Quota QuotaHold
}

func missing(v reflect.Value, prefix string, out *[]string) {
	for i := 0; i < v.NumField(); i++ {
		f, name := v.Field(i), prefix+v.Type().Field(i).Name
		k := f.Kind()
		if k == reflect.Struct {
			missing(f, name+".", out)
		} else if (k == reflect.Interface || k == reflect.Func || k == reflect.Ptr) && f.IsNil() {
			*out = append(*out, name)
		}
	}
}

func FieldNames() []string {
	var out []string
	fieldNames(reflect.TypeOf(Ext{}), "", &out)
	return out
}

func fieldNames(t reflect.Type, prefix string, out *[]string) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name := prefix + f.Name
		*out = append(*out, name)
		if f.Type.Kind() == reflect.Struct {
			fieldNames(f.Type, name+".", out)
		}
	}
}

func (e Ext) Missing() []string {
	var out []string
	missing(reflect.ValueOf(e), "", &out)
	sort.Strings(out)
	return out
}

func unwired(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: "go-p3 送達接線：" + what + " 尚未接上（未支援）"}
}

func upstream(msg string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: msg}
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
