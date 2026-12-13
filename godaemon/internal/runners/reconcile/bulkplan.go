package reconcile

import (
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

type Cand struct {
	BotID              string
	Name               string
	Kind               string
	ManagedBy          string
	Child              bool
	State              string
	AgentStatus        string
	HasUpdate          bool
	NeedsManualInstall bool
	TurnInFlight       bool
	DefaultSession     bool
	BackgroundJobs     *uint32
	JobsUnreadable     bool
}

type skipKind uint8

const (
	skipInvalid skipKind = iota
	skipChild
	skipDefaultSession
	skipNotRunning
	skipWorking
	skipBlocked
	skipUnknownStatus
	skipTurnInFlight
	skipNeedsManualInstall
	skipNoLongerPending
	skipStateUnreadable
	skipHostSuperseded
	skipBackgroundJobs
)

type Skip struct {
	kind skipKind
	jobs uint32
}

var (
	SkipChild              = Skip{kind: skipChild}
	SkipDefaultSession     = Skip{kind: skipDefaultSession}
	SkipNotRunning         = Skip{kind: skipNotRunning}
	SkipWorking            = Skip{kind: skipWorking}
	SkipBlocked            = Skip{kind: skipBlocked}
	SkipUnknownStatus      = Skip{kind: skipUnknownStatus}
	SkipTurnInFlight       = Skip{kind: skipTurnInFlight}
	SkipNeedsManualInstall = Skip{kind: skipNeedsManualInstall}
	SkipNoLongerPending    = Skip{kind: skipNoLongerPending}
	SkipStateUnreadable    = Skip{kind: skipStateUnreadable}
	SkipHostSuperseded     = Skip{kind: skipHostSuperseded}
)

func SkipBackgroundJobs(n uint32) Skip { return Skip{kind: skipBackgroundJobs, jobs: n} }

func (s Skip) Valid() bool { return s.kind != skipInvalid }

func (s Skip) Code() string {
	switch s.kind {
	case skipChild:
		return "child"
	case skipDefaultSession:
		return "default_session"
	case skipNotRunning:
		return "not_running"
	case skipWorking:
		return "working"
	case skipBlocked:
		return "blocked"
	case skipUnknownStatus:
		return "unknown_status"
	case skipTurnInFlight:
		return "turn_in_flight"
	case skipNeedsManualInstall:
		return "needs_manual_install"
	case skipNoLongerPending:
		return "no_longer_pending"
	case skipStateUnreadable:
		return "state_unreadable"
	case skipHostSuperseded:
		return "superseded"
	case skipBackgroundJobs:
		return "background_jobs"
	case skipInvalid:
	}
	return "invalid"
}

func (s Skip) Label() string {
	switch s.kind {
	case skipChild:
		return "子 agent：由父 bot 用 herdr 重開，daemon 不動它的 pane（SPEC §6.5a）"
	case skipDefaultSession:
		return "在你自己的 herdr default session 裡，daemon 不動它的 pane"
	case skipNotRunning:
		return "還在啟動或關閉中"
	case skipWorking:
		return "正在跑，重啟會把這一回合砍掉"
	case skipBlocked:
		return "卡在提問，等人回答"
	case skipUnknownStatus:
		return "狀態不明，不確定它在不在忙"
	case skipTurnInFlight:
		return "還有一回合沒收掉"
	case skipNeedsManualInstall:
		return "新版還沒裝，要先手動安裝（見更新提示裡的指令）才能重啟套用"
	case skipNoLongerPending:
		return "排到它時已經不用重啟了（更新套用過或 run 不在了）"
	case skipStateUnreadable:
		return "讀不到它的狀態，這次沒動它；更新還在等，稍後再按一次"
	case skipHostSuperseded:
		return "主機設定已改變，沒有重啟新主機上的 bot"
	case skipBackgroundJobs:
		return fmt.Sprintf("背景執行中（%d）", s.jobs)
	case skipInvalid:
	}
	return "invalid"
}

func (s Skip) String() string { return s.Code() }

func updatesByRestart(kind string) bool {
	return (kind == "claude" || kind == kinds.MuseClaude) || kind == "codex" || kind == muse.Kind
}

func IsCandidate(c Cand) bool {
	return updatesByRestart(c.Kind) && c.HasUpdate
}

func SkipReason(c Cand) (Skip, bool) {
	switch {
	case c.Child:
		return SkipChild, true
	case c.NeedsManualInstall:
		return SkipNeedsManualInstall, true
	case c.DefaultSession:
		return SkipDefaultSession, true
	case c.State != "running":
		return SkipNotRunning, true
	case c.AgentStatus == "working":
		return SkipWorking, true
	case c.AgentStatus == "blocked":
		return SkipBlocked, true
	case c.AgentStatus != "idle":
		return SkipUnknownStatus, true
	case c.TurnInFlight:
		return SkipTurnInFlight, true
	case c.Kind == muse.Kind && c.JobsUnreadable:
		return SkipStateUnreadable, true
	case c.BackgroundJobs != nil && *c.BackgroundJobs > 0:
		return SkipBackgroundJobs(*c.BackgroundJobs), true
	}
	return Skip{}, false
}

type Skipped struct {
	Cand Cand
	Why  Skip
}

func Plan(cands []Cand) ([]Cand, []Skipped) {
	var goList []Cand
	var skip []Skipped
	for _, c := range cands {
		if !IsCandidate(c) {
			continue
		}
		if w, ok := SkipReason(c); ok {
			skip = append(skip, Skipped{Cand: c, Why: w})
			continue
		}
		goList = append(goList, c)
	}
	return goList, skip
}

type Scope struct {
	Kind string
	Host string
}

type Target struct {
	BotID string
	Name  string
}

func SupervisorLast(targets []Target, supervisor *string) []Target {
	out := append([]Target(nil), targets...)
	if supervisor == nil {
		return out
	}
	for i, t := range out {
		if t.BotID == *supervisor {
			out = append(out[:i:i], out[i+1:]...)
			return append(out, t)
		}
	}
	return out
}
