package health

import (
	"math"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	KindRoleUnavailable     = "role_unavailable"
	KindClassifyFailing     = "inbox_classify_failing"
	KindNotifyExhausted     = "notify_exhausted"
	ClassifyFailureLimit    = uint32(3)
	SpoolFoldStuckLimit     = uint32(3)
	RoleUnavailableHoldSecs = int64(60)
	NeverStalledCutoff      = "0001-01-01T00:00:00.000Z"
)

const maxStalledSecs = math.MaxInt64 / int64(time.Second)

type Observation struct {
	Kind     string
	Resource string
	Severity string
	Detail   string
}

type Key struct {
	Kind     string
	Resource string
}

func (o Observation) Key() Key {
	return Key{Kind: o.Kind, Resource: o.Resource}
}

type Thresholds struct {
	HostDisconnectedSecs  int64
	BotStoppedSecs        int64
	AssignmentStalledSecs int64
	NotifyMaxAttempts     int64
	ApprovalStalledSecs   int64
	ClassifyFailures      uint32
	SpoolFoldStuckRounds  uint32
}

func NewThresholds(hostDisconnectedSecs, botStoppedSecs, assignmentStalledSecs, notifyMaxAttempts, approvalStalledSecs int64) Thresholds {
	return Thresholds{
		ClassifyFailures:      ClassifyFailureLimit,
		SpoolFoldStuckRounds:  SpoolFoldStuckLimit,
		HostDisconnectedSecs:  hostDisconnectedSecs,
		BotStoppedSecs:        botStoppedSecs,
		AssignmentStalledSecs: assignmentStalledSecs,
		NotifyMaxAttempts:     max(notifyMaxAttempts, 1),
		ApprovalStalledSecs:   approvalStalledSecs,
	}
}

func StalledCutoff(now time.Time, secs int64) (string, bool) {
	if secs > maxStalledSecs || secs < -maxStalledSecs {
		return "", false
	}
	return now.Add(-time.Duration(secs) * time.Second).UTC().Format(isoLayout), true
}

type seenAt struct {
	wall int64
	mono ports.MonoTime
}

type Detector struct {
	since        map[Key]seenAt
	pendingOpens map[Key]Observation
}

type IncidentPlan struct {
	Open    []Observation
	Resolve []Key
}

func (d *Detector) Plan(observations []Observation, open []Key, blind []string, t Thresholds, now int64, mono ports.MonoTime) IncidentPlan {
	var plan IncidentPlan
	seen := make([]Key, 0, len(observations))
	for _, obs := range observations {
		seen = append(seen, obs.Key())
	}
	for _, obs := range observations {
		key := obs.Key()
		if d.since == nil {
			d.since = map[Key]seenAt{}
		}
		first, ok := d.since[key]
		if !ok {
			first = seenAt{wall: now, mono: mono}
			d.since[key] = first
		}
		held := max(max(now-first.wall, 0), monoSecs(mono, first.mono))
		if held >= t.neededFor(obs.Kind) || containsKey(open, key) {
			plan.Open = append(plan.Open, obs)
		}
	}
	planned := make(map[Key]bool, len(plan.Open))
	for _, obs := range plan.Open {
		planned[obs.Key()] = true
	}
	for key, obs := range d.pendingOpens {
		if !planned[key] {
			planned[key] = true
			plan.Open = append(plan.Open, obs)
		}
	}
	for _, key := range open {
		if !containsKey(seen, key) && !containsString(blind, key.Kind) {
			plan.Resolve = append(plan.Resolve, key)
		}
	}
	for key := range d.since {
		if !containsKey(seen, key) && !containsString(blind, key.Kind) {
			delete(d.since, key)
		}
	}
	return plan
}

func (t Thresholds) neededFor(kind string) int64 {
	switch kind {
	case "host_disconnected":
		return t.HostDisconnectedSecs
	case "bot_stopped":
		return t.BotStoppedSecs
	case KindRoleUnavailable:
		return RoleUnavailableHoldSecs
	default:
		return 0
	}
}

func monoSecs(now, first ports.MonoTime) int64 {
	if now < first {
		return 0
	}
	return int64(time.Duration(now-first) / time.Second)
}

func containsKey(keys []Key, k Key) bool {
	for _, x := range keys {
		if x == k {
			return true
		}
	}
	return false
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (d *Detector) NoteOpenFailed(obs Observation) {
	if d.pendingOpens == nil {
		d.pendingOpens = map[Key]Observation{}
	}
	d.pendingOpens[obs.Key()] = obs
}

func (d *Detector) AcknowledgeOpen(obs Observation) {
	delete(d.pendingOpens, obs.Key())
}

type Probed struct {
	Seen   []Observation
	Failed []string
}

func (p Probed) OK() bool {
	return len(p.Failed) == 0
}

func Notifiable(kind, resource string, responderConfigured bool) bool {
	switch kind {
	case KindNotifyExhausted:
		return responderConfigured
	case KindRoleUnavailable:
		return resource != RolePatrol.AsStr() || responderConfigured
	case KindClassifyFailing:
		return false
	default:
		return true
	}
}
