package apierrnudge

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
)

const CRIDPrefix = "api-error-nudge:"

const Wait = 30 * time.Second

var CaptureDelays = [4]time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}

func NudgeText(reason string) string {
	return fmt.Sprintf("[來自 AG Man daemon] 上一輪回應被 API 斷線截斷（%s）。請先確認最後一個工具的實際結果，再接著把原本的工作做完；如果已經做完，簡短回報即可。", reason)
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

func hasCode(s, code string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], code)
		if j < 0 {
			return false
		}
		at := i + j
		before := at == 0 || !isDigit(lastRune(s[:at]))
		rest := s[at+len(code):]
		after := rest == "" || !isDigit([]rune(rest)[0])
		if before && after {
			return true
		}
		i = at + 1
	}
}

func lastRune(s string) rune {
	r := []rune(s)
	return r[len(r)-1]
}

func IsTransient(line string) bool {
	l := strings.ToLower(line)
	if classify.KindOf(line) != "api_error" || classify.IsQuotaLimit(line) {
		return false
	}
	if strings.Contains(l, "資安過濾") || strings.Contains(l, "can’t be shown") || strings.Contains(l, "can't be shown") {
		return false
	}
	for _, k := range []string{"invalid_request", "authentication", "permission", "unauthorized", "forbidden", "not_found", "rate limit", "rate_limit", "quota", "credit balance"} {
		if strings.Contains(l, k) {
			return false
		}
	}
	for c := 400; c < 500; c++ {
		if hasCode(l, strconv.Itoa(c)) {
			return false
		}
	}
	for _, k := range []string{"connection lost", "connection error", "overloaded", "econnreset", "timeout", "timed out", "socket hang up", "etimedout"} {
		if strings.Contains(l, k) {
			return true
		}
	}
	for _, c := range []string{"529", "500", "502", "503", "504"} {
		if hasCode(l, c) {
			return true
		}
	}
	return false
}

func Summary(line string) string {
	s := strings.TrimFunc(line, unicode.IsSpace)
	s = strings.TrimLeftFunc(s, func(r rune) bool {
		return r == '⏺' || r == '●' || r == '•' || r == '■' || r == claude.NoticeMark
	})
	s = strings.TrimFunc(s, unicode.IsSpace)
	r := []rune(s)
	if len(r) > 80 {
		r = r[:80]
	}
	return strings.TrimFunc(string(r), unicode.IsSpace)
}

type Armed struct {
	RunID  string
	TurnID string
	Reason string
	At     time.Time
}

type State struct {
	mu      sync.Mutex
	armed   map[string]Armed
	handled map[string]string
	pending map[string]string
}

func New() *State {
	return &State{armed: map[string]Armed{}, handled: map[string]string{}, pending: map[string]string{}}
}

func (s *State) RetainBots(live []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range []map[string]string{s.handled, s.pending} {
		for id := range m {
			if !slices.Contains(live, id) {
				delete(m, id)
			}
		}
	}
	for id := range s.armed {
		if !slices.Contains(live, id) {
			delete(s.armed, id)
		}
	}
}

func (s *State) MarkPending(bot, run string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending[bot] = run
}

func (s *State) PendingCapture(bot string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, ok := s.pending[bot]
	return run, ok
}

func (s *State) StillPending(bot, run string) bool {
	got, ok := s.PendingCapture(bot)
	return ok && got == run
}

func (s *State) ClearPending(bot, run string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending[bot] == run {
		delete(s.pending, bot)
	}
}

type ArmResult int

const (
	ArmSkipped ArmResult = iota
	ArmSelfCut
	ArmArmed
)

func (s *State) Arm(bot, run, turn string, crid *string, line string, now time.Time) ArmResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handled[bot] == turn {
		return ArmSkipped
	}
	s.handled[bot] = turn
	if crid != nil && strings.HasPrefix(*crid, CRIDPrefix) {
		return ArmSelfCut
	}
	s.armed[bot] = Armed{RunID: run, TurnID: turn, Reason: Summary(line), At: now}
	return ArmArmed
}

func (s *State) StillArmed(bot, turn string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.armed[bot]
	return ok && a.TurnID == turn
}

func (s *State) Cancel(bot string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.armed, bot)
}

func (s *State) Take(bot string) (Armed, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.armed[bot]
	delete(s.armed, bot)
	return a, ok
}

type RunView struct {
	ID          string
	State       string
	AgentStatus string
	TurnError   *string
}

type VerdictInput struct {
	Run        *RunView
	HoldAt     *time.Time
	InFlight   bool
	Queued     int64
	LastTurnID *string
}

func Verdict(a Armed, in VerdictInput) error {
	switch {
	case in.Run == nil:
		return fmt.Errorf("no active run")
	case in.Run.ID != a.RunID || in.Run.State != "running":
		return fmt.Errorf("the run changed")
	case in.Run.AgentStatus != "idle":
		return fmt.Errorf("the bot is not idle")
	case in.Run.TurnError == nil || strings.TrimSpace(*in.Run.TurnError) == "":
		return fmt.Errorf("the error was cleared (a new turn started)")
	case in.HoldAt != nil && !in.HoldAt.Before(a.At):
		return fmt.Errorf("the user interrupted")
	case in.InFlight:
		return fmt.Errorf("a turn is in flight")
	case in.Queued > 0:
		return fmt.Errorf("a prompt is queued")
	case in.LastTurnID == nil || *in.LastTurnID != a.TurnID:
		return fmt.Errorf("a new turn was sent meanwhile")
	}
	return nil
}

const VerdictSQL = "SELECT (SELECT COUNT(*) FROM turns WHERE conversation_id = ? AND status = 'queued'),\n" +
	"                (SELECT id FROM turns WHERE run_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1)"

const LatestTurnSQL = "SELECT * FROM turns WHERE run_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1"
