package reconcile

import (
	"encoding/json"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	herdrNameMax         = 32
	agentNameMax         = 24
	botIDTail            = 6
	probeSkipMax         = 64
	freshAdoptionWindow  = 10 * time.Minute
	unverifiedWarnWindow = time.Hour
)

func prefixScore(parent, name string) int {
	if len(name) > len(parent)+1 && strings.HasPrefix(name, parent) && name[len(parent)] == '-' {
		return len(parent)
	}
	return 0
}

func childNameFromAgent(name string) string {
	var b strings.Builder
	n := 0
	for _, c := range name {
		if n == 32 {
			break
		}
		if unicode.IsSpace(c) || c == '@' || c == ',' || c == ':' || c == ';' {
			continue
		}
		b.WriteRune(c)
		n++
	}
	if b.Len() == 0 {
		return "child"
	}
	return b.String()
}

func argvAgentName(argv []string) (string, bool) {
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--name" || a == "-n" {
			if i+1 < len(argv) {
				return argv[i+1], true
			}
			return "", false
		}
		if v, ok := strings.CutPrefix(a, "--name="); ok {
			return v, true
		}
	}
	return "", false
}

func unnamedChildSuffixFrom(paneID, parentAgent string, argvName *string) (string, bool) {
	fits := func(s string) bool { return s != "" && len(parentAgent)+1+len(s) <= herdrNameMax }
	legal := func(s string) bool {
		for _, c := range s {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
				return false
			}
		}
		return !strings.HasPrefix(s, "-") && fits(s)
	}
	if argvName != nil {
		if rest, ok := strings.CutPrefix(*argvName, parentAgent); ok {
			if suffix, ok := strings.CutPrefix(rest, "-"); ok && legal(suffix) {
				return suffix, true
			}
		}
	}
	return unnamedChildSuffix(paneID, parentAgent)
}

func unnamedChildSuffix(paneID, parentAgent string) (string, bool) {
	var slug []byte
	for _, c := range paneID {
		if c < 128 {
			c = unicode.ToLower(c)
		}
		b := byte('-')
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			b = byte(c)
		}
		if b == '-' && (len(slug) == 0 || slug[len(slug)-1] == '-') {
			continue
		}
		slug = append(slug, b)
	}
	s := strings.TrimRight(string(slug), "-")
	room := max(herdrNameMax-(len(parentAgent)+1), 0)
	skip := max(len(s)-room, 0)
	s = strings.TrimLeft(s[skip:], "-")
	return s, s != ""
}

func knownKind(value *string) (string, bool) {
	if value == nil {
		return "", false
	}
	v := strings.ToLower(strings.TrimSpace(*value))
	for _, k := range config.CLIKinds {
		if k == v {
			return k, true
		}
	}
	return "", false
}

func kindFromArgv(argv []string) (string, bool) {
	if len(argv) == 0 {
		return "", false
	}
	exe := argv[0]
	if i := strings.LastIndexByte(exe, '/'); i >= 0 {
		exe = exe[i+1:]
	}
	return knownKind(&exe)
}

func argvOf(p ports.HerdrProcessInfo) []string { return p.Argv }

func trimmedPtr(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

func agentSessionID(a ports.HerdrAgentInfo) (string, bool) {
	s := a.AgentSession
	if s == nil || (s.Kind != nil && *s.Kind != "id") {
		return "", false
	}
	v := strings.TrimSpace(s.Value)
	return v, v != ""
}

func agentSessionPtr(a ports.HerdrAgentInfo) *string {
	if v, ok := agentSessionID(a); ok {
		return &v
	}
	return nil
}

func terminalPtr(a ports.HerdrAgentInfo) *string {
	if a.TerminalID == nil || strings.TrimSpace(*a.TerminalID) == "" {
		return nil
	}
	return a.TerminalID
}

func namePtr(a ports.HerdrAgentInfo) *string {
	if a.Name == "" {
		return nil
	}
	n := a.Name
	return &n
}

func paneIs(run db.Run, pane string) bool { return run.PaneID != nil && *run.PaneID == pane }

func activeState(s string) bool { return s == "starting" || s == "running" || s == "stopping" }

func runIdentity(run db.Run) ports.PaneIdentity {
	return ports.PaneIdentity{PaneID: trimmedPtr(run.PaneID), NativeSessionID: trimmedPtr(run.NativeSessionID), TerminalID: trimmedPtr(run.TerminalID), AgentName: trimmedPtr(run.AgentName)}
}

func matchesRun(run db.Run, a ports.HerdrAgentInfo, child bool) bool {
	if a.PaneID == "" {
		return false
	}
	if !activeState(run.State) && run.NativeSessionID == nil {
		return false
	}
	ours, theirs := runIdentity(run), a.PaneIdentity()
	if ports.ProvenPaneOwnership(ours, theirs, child) {
		if (ours.NativeSessionID != "" && ours.NativeSessionID == theirs.NativeSessionID) ||
			(ours.TerminalID != "" && ours.TerminalID == theirs.TerminalID && ours.AgentName != "" && ours.AgentName == theirs.AgentName) {
			return true
		}
		return paneIs(run, a.PaneID) || trimmedPtr(run.PaneID) == ""
	}
	if child && paneIs(run, a.PaneID) && ours.NativeSessionID != "" && theirs.NativeSessionID == "" && ours.AgentName != "" && ours.AgentName == theirs.AgentName {
		return true
	}
	if !child && paneIs(run, a.PaneID) && theirs.NativeSessionID == "" && theirs.TerminalID == "" && theirs.AgentName == "" {
		return true
	}
	return false
}

func normalizedStatus(raw string) string {
	var s herdr.AgentStatus
	quoted, _ := json.Marshal(raw)
	if err := s.UnmarshalJSON(quoted); err != nil {
		return string(herdr.StatusUnknown)
	}
	return string(s.Normalized())
}

func withinFreshWindow(startedAt string, now time.Time) bool {
	t, err := time.Parse(time.RFC3339Nano, startedAt)
	if err != nil {
		return false
	}
	return now.Sub(t) < freshAdoptionWindow
}

func labelSlug(label string) string {
	var raw []rune
	for _, c := range strings.ToLower(label) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			raw = append(raw, c)
		} else {
			raw = append(raw, '-')
		}
	}
	var collapsed []rune
	for _, c := range raw {
		if c == '-' && len(collapsed) > 0 && collapsed[len(collapsed)-1] == '-' {
			continue
		}
		collapsed = append(collapsed, c)
	}
	slug := strings.Trim(string(collapsed), "-")
	if slug != "" && !(slug[0] >= 'a' && slug[0] <= 'z') {
		slug = "p" + slug
	}
	return slug
}

func agentName(projectLabel, botID string) string {
	lower := []rune(strings.ToLower(botID))
	tail := lower[max(len(lower)-6, 0):]
	var hash []rune
	for _, c := range tail {
		if c < 128 && (unicode.IsLetter(c) || unicode.IsDigit(c)) {
			hash = append(hash, c)
		}
	}
	h := string(hash)
	if h == "" {
		h = "bot"
	}
	slug := labelSlug(projectLabel)
	room := max(agentNameMax-(len(h)+1), 0)
	if len(slug) > room {
		slug = strings.TrimRight(slug[:room], "-")
	}
	if slug == "" {
		return "b-" + h
	}
	return slug + "-" + h
}

func shortChildName(projectLabel, name string) string {
	slug := labelSlug(projectLabel)
	room := agentNameMax - (botIDTail + 1)
	if len(slug) > room {
		slug = strings.TrimRight(slug[:room], "-")
	}
	if slug == "" {
		slug = "b"
	}
	prefix := slug + "-"
	short := name
	for {
		after, ok := strings.CutPrefix(short, prefix)
		if !ok || len(after) < botIDTail {
			break
		}
		alnum := true
		for i := 0; i < botIDTail; i++ {
			c := after[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
				alnum = false
			}
		}
		if !alnum || len(after) <= botIDTail || after[botIDTail] != '-' {
			break
		}
		suffix := after[botIDTail+1:]
		if !lcaux.ValidBotName(suffix) || len(suffix) >= len(short) {
			break
		}
		short = suffix
	}
	return short
}

func childIdentity(parentIdentity *string, parentKind, childKind string) *string {
	if parentKind != childKind || parentIdentity == nil {
		return nil
	}
	v := strings.TrimSpace(*parentIdentity)
	if v == "" {
		return nil
	}
	return &v
}

type statusLineMiss struct {
	misses uint32
	skip   uint32
}

type warnDedupe struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func (w *warnDedupe) first(runID string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen == nil {
		w.seen = map[string]time.Time{}
	}
	for k, at := range w.seen {
		if now.Sub(at) >= unverifiedWarnWindow {
			delete(w.seen, k)
		}
	}
	if _, ok := w.seen[runID]; ok {
		return false
	}
	w.seen[runID] = now
	return true
}

type statusMisses struct {
	mu sync.Mutex
	m  map[string]statusLineMiss
}

func (s *statusMisses) backingOff(runID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	miss, ok := s.m[runID]
	if !ok || miss.skip == 0 {
		return false
	}
	miss.skip--
	s.m[runID] = miss
	return true
}

func (s *statusMisses) missed(runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]statusLineMiss{}
	}
	miss := s.m[runID]
	if miss.misses < ^uint32(0) {
		miss.misses++
	}
	miss.skip = min(uint32(1)<<min(miss.misses-1, 6), probeSkipMax)
	s.m[runID] = miss
}

func (s *statusMisses) clear(runID string) {
	s.mu.Lock()
	delete(s.m, runID)
	s.mu.Unlock()
}
