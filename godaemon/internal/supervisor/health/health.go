package health

import "github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"

const (
	ReasonNeedsLogin   = policy.ReasonNeedsLogin
	ReasonWaitingQuota = "waiting_quota"
	ReasonNoRun        = "no_run"
)

var severities = [...]string{"healthy", "unknown", "degraded", "critical"}

func severityRank(s string) int {
	for i, x := range severities {
		if x == s {
			return i
		}
	}
	return 0
}

func Worst(a, b string) string {
	if severityRank(a) >= severityRank(b) {
		return a
	}
	return b
}

type RoleKind int

const (
	RoleNotConfigured RoleKind = iota
	RoleAvailable
	RoleUnavailable
	RoleUnknown
)

type RoleState struct {
	Kind   RoleKind
	reason string
}

func unavailable(reason string) RoleState {
	return RoleState{Kind: RoleUnavailable, reason: reason}
}

func (s RoleState) UnavailableReason() (string, bool) {
	return s.reason, s.Kind == RoleUnavailable
}

func (s RoleState) IsUnavailable() bool {
	return s.Kind == RoleUnavailable
}

type RoleEvidence struct {
	ReadFailed      bool
	BotID           *string
	Status          string
	BotLookupFailed bool
	BotLive         bool
	RunLookupFailed bool
	HasActiveRun    bool
	Fault           *string
}

func DecideRole(e RoleEvidence) RoleState {
	if e.ReadFailed {
		return RoleState{Kind: RoleUnknown}
	}
	if e.BotID == nil {
		return RoleState{Kind: RoleNotConfigured}
	}
	switch e.Status {
	case "needs_login":
		return unavailable(ReasonNeedsLogin)
	case "waiting_quota":
		return unavailable(ReasonWaitingQuota)
	}
	if e.BotLookupFailed {
		return RoleState{Kind: RoleUnknown}
	}
	if !e.BotLive {
		return unavailable(ReasonNoRun)
	}
	if e.RunLookupFailed {
		return RoleState{Kind: RoleUnknown}
	}
	if !e.HasActiveRun {
		return unavailable(ReasonNoRun)
	}
	if e.Fault != nil {
		return unavailable(*e.Fault)
	}
	return RoleState{Kind: RoleAvailable}
}

type ResponderView struct {
	Status         string
	Reason         *string
	WakePending    int64
	DesiredRunning bool
}

func ResponderSeverity(r ResponderView) string {
	waiting := r.WakePending > 0
	switch {
	case r.Reason != nil && *r.Reason == ReasonNeedsLogin:
		return "critical"
	case r.Status == "needs_login":
		return "critical"
	case r.Reason != nil && *r.Reason == ReasonNoRun:
		if r.DesiredRunning || waiting {
			return "degraded"
		}
		return "healthy"
	case r.Reason != nil:
		return "degraded"
	case r.Status == "not_configured", r.Status == "idle", r.Status == "busy", r.Status == "starting":
		return "healthy"
	case r.Status == "waiting_quota":
		return "degraded"
	case r.DesiredRunning || waiting:
		return "degraded"
	default:
		return "healthy"
	}
}

func InboxState(supervisorStatus string) string {
	switch supervisorStatus {
	case "idle", "busy":
		return "running"
	default:
		return supervisorStatus
	}
}

func InboxSeverity(managerSeverity, responderSeverity string) string {
	return managerSeverity + "/" + responderSeverity
}

func managerDown(inboxState string) bool {
	switch inboxState {
	case "stopped", "starting", "not_configured":
		return true
	}
	return false
}

type healthState struct {
	severity string
	state    string
}

type pendingHealth struct {
	state    healthState
	eventKey string
}

type Debounce struct {
	newID      func() string
	last       *healthState
	pending    *pendingHealth
	suppressed bool
}

func NewDebounce(newID func() string) *Debounce {
	return &Debounce{newID: newID}
}

func (d *Debounce) Observe(severity, supervisorStatus string) bool {
	key := healthState{severity: severity, state: InboxState(supervisorStatus)}
	changed := d.last == nil || *d.last != key
	if managerDown(key.state) {
		if changed || d.pending != nil {
			d.suppressed = true
		}
		return false
	}
	if d.pending != nil && d.pending.state == key {
		return true
	}
	if changed || d.suppressed {
		d.pending = &pendingHealth{
			state:    key,
			eventKey: "health:" + key.severity + ":" + key.state + ":" + d.newID(),
		}
		return true
	}
	d.pending = nil
	return false
}

func (d *Debounce) PendingEventKey() (string, bool) {
	if d.pending == nil {
		return "", false
	}
	return d.pending.eventKey, true
}

func (d *Debounce) Acknowledge() {
	if d.pending == nil {
		return
	}
	state := d.pending.state
	d.last = &state
	d.suppressed = false
	d.pending = nil
}
