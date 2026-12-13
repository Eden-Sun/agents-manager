package idlesleep

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const DefaultIdleMinutes int64 = 90

const sweepEverySecs int64 = 60

const SweepTimeout = 15 * time.Minute

const inspectTimeout = 30 * time.Second

var idleMinutesOnce = sync.OnceValue(func() int64 { return parseIdleMinutes(os.Getenv("AM_IDLE_SLEEP_MINUTES")) })

func IdleMinutes() int64 { return idleMinutesOnce() }

func parseIdleMinutes(raw string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n < 0 {
		return DefaultIdleMinutes
	}
	return n
}

type Cand struct {
	BotID           string
	Name            string
	ManagedBy       string
	IsSupervisor    bool
	IsPrimary       bool
	IsShareBot      bool
	IsExpertAdvisor bool
	State           string
	AgentStatus     string
	TurnInFlight    bool
	QueuedTurn      bool
	OpenAssignment  bool
	LiveChildren    bool
	BackgroundShell bool
	Resumable       bool
	IdleMinutes     int64
}

type Skip int

const (
	SkipNone Skip = iota
	SkipSupervisor
	SkipShareBot
	SkipPrimary
	SkipExpertAdvisor
	SkipTeamMember
	SkipChild
	SkipNotRunning
	SkipWorking
	SkipBlocked
	SkipUnknownStatus
	SkipTurnInFlight
	SkipQueuedTurn
	SkipOpenAssignment
	SkipLiveChildren
	SkipBackgroundShell
	SkipNoResume
	SkipStillWarm
)

var skipCodes = map[Skip]string{
	SkipSupervisor:      "supervisor",
	SkipShareBot:        "share_bot",
	SkipPrimary:         "primary",
	SkipExpertAdvisor:   "expert_advisor",
	SkipTeamMember:      "team_member",
	SkipChild:           "child",
	SkipNotRunning:      "not_running",
	SkipWorking:         "working",
	SkipBlocked:         "blocked",
	SkipUnknownStatus:   "unknown_status",
	SkipTurnInFlight:    "turn_in_flight",
	SkipQueuedTurn:      "queued_turn",
	SkipOpenAssignment:  "open_assignment",
	SkipLiveChildren:    "live_children",
	SkipBackgroundShell: "background_shell",
	SkipNoResume:        "no_resume",
	SkipStillWarm:       "still_warm",
}

func (s Skip) Code() string { return skipCodes[s] }

func Decide(c Cand, threshold int64) Skip {
	switch {
	case c.IsSupervisor:
		return SkipSupervisor
	case c.IsShareBot:
		return SkipShareBot
	case c.IsPrimary:
		return SkipPrimary
	case c.IsExpertAdvisor:
		return SkipExpertAdvisor
	}
	switch c.ManagedBy {
	case "team":
		return SkipTeamMember
	case "child":
		return SkipChild
	}
	if c.State != "running" {
		return SkipNotRunning
	}
	switch c.AgentStatus {
	case "working":
		return SkipWorking
	case "blocked":
		return SkipBlocked
	case "idle":
	default:
		return SkipUnknownStatus
	}
	switch {
	case c.TurnInFlight:
		return SkipTurnInFlight
	case c.QueuedTurn:
		return SkipQueuedTurn
	case c.OpenAssignment:
		return SkipOpenAssignment
	case c.LiveChildren:
		return SkipLiveChildren
	case c.BackgroundShell:
		return SkipBackgroundShell
	case !c.Resumable:
		return SkipNoResume
	case c.IdleMinutes < threshold:
		return SkipStillWarm
	}
	return SkipNone
}

func validAgySessionID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func canResumeNative(kind, session string) bool {
	if strings.TrimSpace(session) == "" {
		return false
	}
	switch kinds.Harness(kind) {
	case "claude", "grok", "codex":
		return true
	case "agy":
		return validAgySessionID(strings.TrimSpace(session))
	}
	return false
}

func resumable(kind string, session, transcript *string, local bool, exists func(string) bool) bool {
	if session == nil || strings.TrimSpace(*session) == "" {
		return false
	}
	sid := strings.TrimSpace(*session)
	if !canResumeNative(kind, sid) {
		return false
	}
	if transcript != nil && local {
		if t := strings.TrimSpace(*transcript); t != "" {
			return exists(t)
		}
	}
	return true
}

func minutesSince(iso string, now time.Time) int64 {
	t, ok := rstime.ParseRFC3339(iso)
	if !ok {
		return 0
	}
	sec, nanos := t.Split()
	d := now.Sub(time.Unix(sec, int64(nanos)))
	return int64(d / time.Minute)
}
