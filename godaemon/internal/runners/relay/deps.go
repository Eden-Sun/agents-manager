package relay

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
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

func classify(err error) (DenyKind, string) {
	var pe *PolicyError
	if errors.As(err, &pe) && pe != nil {
		reason := pe.Reason
		if pe.Kind == DenyUnavailable && reason == "" {
			reason = "relay policy unavailable"
		}
		return pe.Kind, reason
	}
	return DenyUnavailable, err.Error()
}

var errPolicyMissing = &PolicyError{Kind: DenyUnavailable, Reason: "relay policy is not wired; refusing"}

func (d *Deps) allowed(ctx context.Context, from, to string, a Admission) error {
	if d.Policy == nil {
		return errPolicyMissing
	}
	return d.Policy.PromptAllowed(ctx, from, to, a)
}

func (d *Deps) basis(ctx context.Context, from, to string, a Admission) (*string, error) {
	if d.Policy == nil {
		return nil, errPolicyMissing
	}
	return d.Policy.PromptBasis(ctx, from, to, a)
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

type Announcer interface {
	AnnounceRevoked(ctx context.Context, turn ports.TurnID, revoked queue.Revoked)
}

type ClusterClaimer interface {
	ClaimTarget(ctx context.Context, requestID, to, cluster string) (*string, error)
	SkipRefused(requestID, botID string)
}

type APIBots interface {
	TotalCapReached(ctx context.Context, kind string) (reached bool, capUSD, spentUSD string, err error)
	NativeStart(ctx context.Context, botID string) (failure *string, err error)
	NativePrompt(ctx context.Context, botID, text, clientRequestID string) (string, error)
}

type Queueable interface {
	PromptRelayedQueueable(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string, queueClass ports.QueueClass) (ports.PromptOut, error)
}

type PlanReader interface {
	PlanForAccount(quota.Identities, string, string, *string) (string, bool)
}

type Deps struct {
	Quotas     PlanReader
	Identities quota.Identities
	Store      *db.CoreStore
	Locks      *Locks
	Policy     Policy
	Prompter   Prompter
	Turns      Queueable
	Ledger     Ledger
	Inbox      lcaux.InboxPusher
	Announce   Announcer
	Clusters   ClusterClaimer
	APIBots    APIBots

	Activity   ActivityProbe
	Background BackgroundJobs
	Clock      ports.Clock
	Config     ports.ConfigReader

	Gate    *Gate
	Herdr   HerdrAgents
	Hosts   SpawnHosts
	Roles   SpawnRoles
	Support SpawnSupport

	Mode     ports.Mode
	Watch    AnnounceWatch
	Sessions HostSessions
	Relays   *agentrelay.Store
	Emit     func(kind string, payload map[string]any)
}

var ErrNotWired = errors.New("relay runner: a dependency is not wired")

var errMissingDeps = errors.New("relay runner: store or locks not wired")

func (d *Deps) ready() error {
	if d == nil || d.Store == nil || d.Locks == nil {
		return errMissingDeps
	}
	return nil
}
