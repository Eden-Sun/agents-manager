package delivery

import (
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

type DeliveredKind int

const (
	DeliveredNone DeliveredKind = iota
	Submitted
	Handed
	NotAttempted
	Unproven
	Unverified
)

type Delivered struct {
	Kind   DeliveredKind
	Reason string
	Retry  bool
	InBox  bool
}

type DeliveryRecord = stop.DeliveryRecord

func (d Delivered) Record() (DeliveryRecord, bool) {
	switch d.Kind {
	case Submitted:
		return DeliveryRecord{Stored: "ok", Verified: true}, true
	case Handed:
		return DeliveryRecord{Stored: "ok", AutoResend: true}, true
	case Unverified:
		return DeliveryRecord{Stored: "ok"}, true
	case Unproven, DeliveredNone:
		return DeliveryRecord{Stored: "unknown", AutoResend: true}, true
	case NotAttempted:
	}
	return DeliveryRecord{}, false
}

type LogFormat int

const (
	LogClaude LogFormat = iota
	LogCodex
	LogAgy
)

type ProofKind int

const (
	ProofEchoRow ProofKind = iota
	ProofTranscript
	ProofUnverified
)

type Proof struct {
	Kind      ProofKind
	Format    LogFormat
	Path      string
	SessionID string

	AbsentAtBaseline bool
}

type Submit int

const (
	SubmitEnter Submit = iota
	SubmitSendNow
)

func (s Submit) Keys() []string {
	if s == SubmitSendNow {
		return []string{"ctrl+x", "ctrl+s"}
	}
	return []string{"Enter"}
}

type PlanKind int

const (
	PlanNone PlanKind = iota
	PlanAgentPrompt
	PlanType
)

type Plan struct {
	Kind   PlanKind
	Target string
	Pane   string
	Proof  Proof
	Submit Submit
}

func (p Plan) SubmittingWith(s Submit) Plan {
	if p.Kind == PlanType {
		p.Submit = s
	}
	return p
}

const (
	TypeSettleMS         = 700
	EchoNeedleChars      = 24
	EchoNeedleMinChars   = 4
	FoldedPasteChars     = 800
	FoldedPasteNewlines  = 2
	UnverifiedSettleRnds = 4
	LatePasteRounds      = 7
	SubmitSettleMS       = 1200
	SubmitChecks         = 3
	DeliverScanLines     = 400
	ScanSource           = "recent_unwrapped"
	MaxProvableChars     = 200_000
	rowSafetyCols        = 6
	museSubmitGap        = 300 * time.Millisecond
)

func submitGap(kind string) time.Duration {
	if kind == "muse" {
		return museSubmitGap
	}
	return 0
}
