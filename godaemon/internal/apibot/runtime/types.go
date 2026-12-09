package runtime

import (
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

type FullKey struct {
	BotID  string
	RunID  string
	TurnID string
}

type RunKey struct {
	BotID string
	RunID string
}

type Completion int

const (
	CompletionCompleted Completion = iota + 1
	CompletionCancelled
	CompletionFailed
)

type JoinError int

const (
	JoinUnconfirmed JoinError = iota + 1
	JoinIdentityMismatch
)

type joinKind int

const (
	joinPending joinKind = iota
	joinJoined
	joinTimedOut
)

type JoinState struct {
	kind       joinKind
	completion Completion
	err        JoinError
}

func (s JoinState) Pending() bool { return s.kind == joinPending }

func (s JoinState) TimedOut() bool { return s.kind == joinTimedOut }

func (s JoinState) Joined() bool { return s.kind == joinJoined }

func (s JoinState) JoinedOK() bool { return s.kind == joinJoined && s.err == 0 }

func (s JoinState) CompletedOrFailed() bool {
	return s.JoinedOK() && (s.completion == CompletionCompleted || s.completion == CompletionFailed)
}

type joinCell struct {
	mu      sync.Mutex
	state   JoinState
	changed chan struct{}
}

func newJoinCell() *joinCell { return &joinCell{changed: make(chan struct{})} }

func (c *joinCell) get() JoinState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

func (c *joinCell) set(state JoinState) {
	c.mu.Lock()
	c.state = state
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
}

func (c *joinCell) snapshot() (JoinState, <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state, c.changed
}

type Finalized struct {
	Identity core.AdapterIdentity
	Revision int64
	Payload  core.Payload
}

type tag struct{ _ byte }

type controlRecord struct {
	identity    *tag
	cancel      func()
	joined      *joinCell
	finalized   *Finalized
	ownerExited bool
}

type SessionCursor struct {
	Identity core.AdapterIdentity
	Revision int64
}

type turnNotes struct {
	failReason      *string
	capReached      *int
	timeLimited     *uint64
	compaction      *string
	modelSwitch     *string
	userInterrupted bool
}
