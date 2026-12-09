package policy

import "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"

const (
	RoleResponder = "responder"
	RolePatrol    = "patrol"

	ReasonNeedsLogin    = "needs_login"
	ReasonNotifyStalled = "notify_stalled"

	NotifyStallLimit = 3
)

var Watched = [...]string{RoleResponder, RolePatrol}

func IsWatched(role string) bool {
	for _, r := range Watched {
		if r == role {
			return true
		}
	}
	return false
}

type RoleFault struct {
	Reason      *string
	FailedTurns map[string]struct{}
	ProbeFailed bool
	Since       *string
}

type Probe int

const (
	ProbeUnavailable Probe = iota
	ProbeLoggedIn
	ProbeLoggedOut
)

func Reason(loggedOut bool, failedTurns int) *string {
	switch {
	case loggedOut:
		s := ReasonNeedsLogin
		return &s
	case failedTurns >= NotifyStallLimit:
		s := ReasonNotifyStalled
		return &s
	}
	return nil
}

func QuotaBlank(stale bool, q *quota.Quota) bool {
	if stale || q == nil {
		return true
	}
	return q.FiveHour == nil && q.SevenDay == nil
}

func Advance(prev RoleFault, configured bool, probe Probe, now string) (RoleFault, bool) {
	if !configured {
		return RoleFault{}, false
	}
	next := prev
	next.ProbeFailed = probe == ProbeUnavailable
	screenSaysLoggedOut := probe == ProbeLoggedOut
	if probe == ProbeUnavailable {
		screenSaysLoggedOut = prev.Reason != nil && *prev.Reason == ReasonNeedsLogin
	}
	reason := Reason(screenSaysLoggedOut, len(prev.FailedTurns))
	changed := !sameReason(prev.Reason, reason)
	if changed {
		next.Since = nil
		if reason != nil {
			s := now
			next.Since = &s
		}
	}
	next.Reason = reason
	return next, true
}

func sameReason(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func NoteNotifyRound(f *RoleFault, failed map[string]struct{}, anyCompleted bool) {
	if len(failed) == 0 && !anyCompleted {
		return
	}
	if anyCompleted {
		f.FailedTurns = nil
		return
	}
	if f.FailedTurns == nil {
		f.FailedTurns = make(map[string]struct{}, len(failed))
	}
	for id := range failed {
		f.FailedTurns[id] = struct{}{}
	}
}
