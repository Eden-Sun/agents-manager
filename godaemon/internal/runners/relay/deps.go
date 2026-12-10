package relay

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Admission int

const (
	AdmitNewRequest Admission = iota + 1
	AdmitDeliver
	AdmitResultNotice
)

type DenyKind int

const (
	DenyUnavailable DenyKind = iota
	DenyDenied
	DenyMemberDisabled
)

type PolicyError struct {
	Kind   DenyKind
	Reason string
}

func (e *PolicyError) Error() string { return e.Reason }

type Policy interface {
	PromptAllowed(ctx context.Context, from, to string, admission Admission) error
	PromptBasis(ctx context.Context, from, to string, admission Admission) (*string, error)
}

type RelaySrc struct {
	From         *string
	Auth         *string
	DaemonNotice bool
}

type Prompter interface {
	PromptQueueIfBusy(ctx context.Context, botID, text, clientRequestID string, attachmentIDs []string, src RelaySrc) (ports.PromptOut, error)
}

type Ledger interface {
	RedirectToDeputy(ctx context.Context, projectID, managerID, deputyID, requestID, promptText string) error
	DigestLines(ctx context.Context, projectID, deputyID string) ([]string, error)
}

type Queueable interface {
	PromptRelayedQueueable(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string, queueClass ports.QueueClass) (ports.PromptOut, error)
}

type Deps struct {
	Store    *db.CoreStore
	Locks    *Locks
	Policy   Policy
	Prompter Prompter
	Turns    Queueable
	Ledger   Ledger
	Inbox    lcaux.InboxPusher
}

var errMissingDeps = errors.New("relay runner: store or locks not wired")

func (d *Deps) ready() error {
	if d == nil || d.Store == nil || d.Locks == nil {
		return errMissingDeps
	}
	return nil
}
