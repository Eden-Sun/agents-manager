package changelogtext

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/changelog"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/msgtranslate/zhconvert"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const (
	UseCase      = "changelog_translate"
	localHost    = "local"
	retryFloor   = time.Minute
	writeTimeout = 10 * time.Second
)

var autoKinds = []string{"claude", "codex", "herdr", "agy", "grok"}

type Lookup func(ctx context.Context, host, kind, from, to string) changelog.Reply

type Query struct {
	Kind, Host, From, To string
}

type Service struct {
	API                 *claudeapi.API
	Client              claudeapi.Messages
	Keys                claudeapi.Keys
	Files               ports.LocalFS
	Clock               ports.Clock
	DataDir             string
	Config              func() (config.Config, bool)
	Lookup              Lookup
	Spawn               func(run func(ctx context.Context))
	WhatsNewWaitTimeout time.Duration

	gate             sync.Mutex
	settled          bool
	started          bool
	startedIDs       map[string]struct{}
	whatsNewInFlight map[string]*whatsNewCall
	pruning          atomic.Bool
	warnLegacy       sync.Once
	retryMu          sync.Mutex
	retryPending     map[string]bool
}

func (s *Service) store() store { return store{files: s.Files, dir: s.DataDir} }

func (s *Service) settings() (config.Config, limits, bool) {
	cfg, ok := s.Config()
	if !ok {
		return cfg, limits{}, false
	}
	if t := cfg.ChangelogTranslate; t.MaxTokens != nil || t.TimeoutMS != nil {
		s.warnLegacy.Do(func() {
			slog.Warn("[changelog_translate] max_tokens and timeout_ms are deprecated and ignored; the model maximum and [claude_api] timeout_ms are used")
		})
	}
	return cfg, limitsOf(cfg), true
}

func (s *Service) locked(ctx context.Context, f func(st store)) {
	s.gate.Lock()
	settled := false
	if !s.settled {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		err := s.store().settle(work, db.Now(), s.startedIDs)
		cancel()
		if err == nil {
			s.settled, settled = true, true
			s.startedIDs = nil
		} else {
			slog.Warn("changelog translation recovery failed", "error", err)
		}
	}
	f(s.store())
	s.gate.Unlock()
	if settled {
		s.schedulePrune()
	}
}

func (s *Service) Get(ctx context.Context, q Query) (map[string]any, bool) {
	return s.body(ctx, q, func(ctx context.Context, p plan) map[string]any {
		var out map[string]any
		s.locked(ctx, func(st store) { out = s.stored(ctx, st, p) })
		return out
	})
}

func (s *Service) Post(ctx context.Context, q Query) (map[string]any, bool) {
	return s.body(ctx, q, func(ctx context.Context, p plan) map[string]any {
		var out map[string]any
		var send *sending
		s.locked(ctx, func(st store) { out, send = s.decide(ctx, st, p) })
		s.enqueue(send)
		return out
	})
}

func (s *Service) body(ctx context.Context, q Query, enabled func(ctx context.Context, p plan) map[string]any) (map[string]any, bool) {
	cfg, lim, ok := s.settings()
	if !ok {
		return nil, false
	}
	kind, host := orDefault(q.Kind, "claude"), orDefault(q.Host, localHost)
	on := cfg.ChangelogTranslate.Enabled
	reply := s.Lookup(ctx, host, kind, strings.TrimSpace(q.From), strings.TrimSpace(q.To))
	var out map[string]any
	switch {
	case !reply.Found && !on:
		out = bare(false, "unconfigured")
	case !reply.Found:
		out = bare(true, "skipped")
	case !on:
		p := planInput(kind, lim, reply.Sections)
		s.locked(ctx, func(st store) {
			j, err := st.load(ctx, p.fp)
			switch {
			case err == nil && j.settled():
				out = jobView(false, j, "")
			case errors.Is(err, errCorrupt):
				out = failedView("bad_format", "ledger")
			default:
				out = bare(false, "unconfigured")
			}
		})
	case targets[lim.lang] == "":
		out = failedView("bad_format", "lang")
	default:
		out = enabled(ctx, planInput(kind, lim, reply.Sections))
	}
	if !reply.Found || on && targets[lim.lang] == "" {
		s.locked(ctx, func(store) {})
	}
	out["auto"] = cfg.ChangelogTranslate.Auto
	return out, true
}

func (s *Service) stored(ctx context.Context, st store, p plan) map[string]any {
	j, err := st.load(ctx, p.fp)
	if errors.Is(err, errCorrupt) {
		return failedView("bad_format", "ledger")
	}
	if err != nil || !j.settled() {
		if v := covered(p, st.jobs(ctx)); v != nil {
			return v
		}
	}
	if err == nil {
		return jobView(true, j, s.attemptsBlock(j, p.lim))
	}
	if _, err := s.Keys.ReadKey(ctx, p.lim.keyFile); err != nil {
		return bare(true, "unconfigured")
	}
	return p.absentView()
}

func covered(p plan, jobs []job) map[string]any {
	for _, j := range jobs {
		if !j.settled() || !p.sameSources(j) {
			continue
		}
		sections := make([]outSection, 0, len(p.included))
		for _, want := range p.included {
			if i := slices.IndexFunc(j.Sections, func(s outSection) bool { return s.Version == want.Version }); i >= 0 {
				sections = append(sections, j.Sections[i])
			}
		}
		if len(sections) != len(p.included) {
			continue
		}
		v := p.view(stateCompleted)
		v["sections"], v["coverage"], v["reused"] = sections, p.coverage(), true
		return v
	}
	if slices.ContainsFunc(jobs, func(j job) bool { return j.Fingerprint != p.fp && j.busy() && p.sameSources(j) }) {
		return p.view(stateInFlight)
	}
	return nil
}

type sending struct {
	fp, attempt string
	request     claudeapi.Request
}

func (s *Service) decide(ctx context.Context, st store, p plan) (map[string]any, *sending) {
	if targets[p.lim.lang] == "" {
		return failedView("bad_format", "lang"), nil
	}
	j, err := st.load(ctx, p.fp)
	if errors.Is(err, errCorrupt) {
		return failedView("bad_format", "ledger"), nil
	}
	exists, jobs := err == nil, st.jobs(ctx)
	if !exists || !j.settled() && !j.busy() {
		if v := covered(p, jobs); v != nil {
			return v, nil
		}
	}
	if exists {
		if j.settled() || j.busy() || retryBlocked(j) {
			return jobView(true, j, ""), nil
		}
		if at := s.attemptsBlock(j, p.lim); at != "" {
			return jobView(true, j, at), nil
		}
	}
	if e := claudeapi.CheckEndpoint(p.lim.endpoint); e != nil {
		return failedView(string(e.Kind), e.Detail), nil
	}
	now := s.Clock.Now()
	spent, busy := s.whatsNewRecentSends(ctx, now), len(s.whatsNewInFlight)
	for _, other := range jobs {
		spent += recentSends(other, now)
		if other.Fingerprint != p.fp && other.busy() {
			busy++
		}
	}
	if p.lim.maxPerHour > 0 && spent >= p.lim.maxPerHour {
		return budgetView("hourly", hourlyRetry(jobs, now)), nil
	}
	if busy >= p.lim.maxInFlight {
		return budgetView("in_flight", db.IsoIn(2)), nil
	}
	key, err := s.Keys.ReadKey(ctx, p.lim.keyFile)
	if err != nil {
		return bare(true, "unconfigured"), nil
	}
	if !exists {
		j = p.blank()
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	path, id := st.path(p.fp), db.NewULID()
	j.Attempts = append(j.Attempts, attempt{ID: id, StartedAt: db.Now(), State: stateReserved, RequestedModel: p.lim.model})
	if st.save(work, path, j) != nil {
		return failedView("http", "ledger"), nil
	}
	a := j.last()
	a.State, a.Sent = stateInFlight, true
	if st.save(work, path, j) != nil {
		why, at := "not_sent", db.Now()
		a.State, a.Sent, a.Error, a.FinishedAt = stateInterrupted, false, &why, &at
		repair, stop := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		_ = st.save(repair, path, j)
		stop()
		return jobView(true, j, ""), nil
	}
	s.started = true
	if !s.settled {
		if s.startedIDs == nil {
			s.startedIDs = make(map[string]struct{})
		}
		s.startedIDs[id] = struct{}{}
	}
	return jobView(true, j, ""), &sending{fp: p.fp, attempt: id, request: claudeapi.Request{
		Endpoint: p.lim.endpoint, Key: key, Model: p.lim.model, Effort: p.lim.effort, MaxTokens: p.lim.maxTokens,
		Timeout: time.Duration(p.lim.timeoutMS) * time.Millisecond, Format: outputSchema(), Prompt: p.prompt(),
	}}
}

func (s *Service) enqueue(send *sending) {
	if send == nil {
		return
	}
	s.Spawn(func(ctx context.Context) { s.run(ctx, *send) })
}

func (s *Service) run(ctx context.Context, send sending) {
	var included []string
	known := false
	if j, err := s.store().load(ctx, send.fp); err == nil {
		included, known = j.IncludedVersions, true
	} else {
		slog.Warn("changelog translation job unreadable; ledger classifies this reply without the content check", "fingerprint", send.fp, "error", err)
	}
	out, usage, failed := s.API.Recorded(ctx, s.Client, send.request, UseCase, func(o claudeapi.Outcome) claudeapi.Kind {
		ok := o.StopReason == "end_turn" && usageOf(o.Usage) != nil
		if ok && known {
			_, why := validate(o.Text, included)
			ok = why == ""
		}
		if ok {
			return ""
		}
		return claudeapi.KindBadResponse
	})
	if ctx.Err() != nil && failed != nil {
		return
	}
	persist, stop := claudeapi.PersistContext(ctx)
	defer stop()
	s.gate.Lock()
	s.finish(persist, send, out, usage, failed)
	settled := s.settled
	s.gate.Unlock()
	if settled {
		s.schedulePrune()
	}
}

func (s *Service) finish(ctx context.Context, send sending, out claudeapi.Outcome, usage *claudeapi.Usage, failed *claudeapi.Error) {
	st := s.store()
	j, err := st.load(ctx, send.fp)
	if err != nil {
		return
	}
	a := j.attempt(send.attempt)
	if a == nil {
		return
	}
	now, backoff := db.Now(), db.IsoIn(backoffSecs(j.sent()))
	a.FinishedAt = &now
	fail := func(kind, why string, used *storedUsage, retry string) {
		a.State, a.ErrorKind, a.Error, a.Usage, a.RetryAfter = stateFailed, &kind, &why, used, &retry
	}
	var parsed modelOut
	switch used := usageOf(out.Usage); {
	case failed != nil && failed.Kind == claudeapi.KindTimeout:
		fail("timeout", "timeout", usageOf(usage), backoff)
	case failed != nil && failed.Kind == claudeapi.KindRateLimited:
		fail("rate_limited", "rate_limited", usageOf(usage), db.IsoIn(retryAfterSecs(failed.RetryAfterSecs)))
	case failed != nil && failed.Kind == claudeapi.KindNoCredits:
		fail("no_credits", "no_credits", usageOf(usage), db.IsoIn(3600))
	case failed != nil:
		fail("http", "http", usageOf(usage), backoff)
	default:
		a.Model, a.StopReason = given(out.Model), given(shortStop(out.StopReason))
		why := "missing_usage"
		switch {
		case out.StopReason == "":
			why = "stop"
		case out.StopReason != "end_turn":
			why = *a.StopReason
		case used != nil:
			parsed, why = validate(out.Text, j.IncludedVersions)
		}
		if why != "" {
			fail("bad_format", why, used, backoff)
			break
		}
		a.State, a.ErrorKind, a.Error, a.Usage, a.RetryAfter = stateCompleted, nil, nil, used, nil
		j.Summary, j.Sections = localize(j.Lang, parsed)
	}
	_ = st.save(ctx, st.path(send.fp), j)
}

func given(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func shortStop(s string) string {
	if s == "" || slices.Contains([]string{"max_tokens", "refusal", "end_turn", "stop"}, s) {
		return s
	}
	return "stop"
}

func usageOf(u *claudeapi.Usage) *storedUsage {
	if u == nil || u.InputTokens == nil || u.OutputTokens == nil {
		return nil
	}
	v := storedUsage{
		InputTokens:              u.InputTokens,
		OutputTokens:             u.OutputTokens,
		CacheCreationInputTokens: u.CacheCreationInputTokens,
		CacheReadInputTokens:     u.CacheReadInputTokens,
	}
	return &v
}

type modelOut struct {
	Summary  []string     `json:"summary"`
	Sections []outSection `json:"sections"`
}

func validate(text string, included []string) (modelOut, string) {
	var out modelOut
	if err := serdejson.UnmarshalStringWithOptions(text, &out, serdejson.UnmarshalOptions{DenyUnknownFields: true}); err != nil {
		return modelOut{}, "schema"
	}
	blank := func(s string) bool { return strings.TrimSpace(s) == "" }
	if len(out.Summary) < 3 || len(out.Summary) > 5 || slices.ContainsFunc(out.Summary, blank) {
		return modelOut{}, "summary"
	}
	if len(out.Sections) != len(included) {
		return modelOut{}, "sections"
	}
	for i, s := range out.Sections {
		if s.Version != included[i] || blank(s.Body) {
			return modelOut{}, "sections"
		}
	}
	return out, ""
}

func localize(lang string, m modelOut) ([]string, []outSection) {
	if lang == "zh-Hant" {
		for i := range m.Summary {
			m.Summary[i] = zhconvert.ToTraditional(m.Summary[i])
		}
		for i := range m.Sections {
			m.Sections[i].Body = zhconvert.ToTraditional(m.Sections[i].Body)
		}
	}
	return m.Summary, m.Sections
}

func backoffSecs(sent int) int64 {
	switch {
	case sent <= 1:
		return 60
	case sent == 2:
		return 300
	case sent == 3:
		return 1800
	}
	return 3600
}

func retryAfterSecs(secs *uint64) int64 {
	if secs == nil {
		return 15
	}
	return int64(min(max(*secs, 1), 3600))
}

func retryBlocked(j job) bool {
	a := j.last()
	if a == nil || j.settled() || j.busy() || a.RetryAfter == nil {
		return false
	}
	if _, ok := triageledger.ParseTime(*a.RetryAfter); !ok {
		return true
	}
	return triageledger.CmpTS(*a.RetryAfter, db.Now()) > 0
}

func iso(t time.Time) string { return rstime.Time{Instant: t}.ISOMillis() }

func (s *Service) attemptsBlock(j job, lim limits) string {
	if j.settled() || j.busy() || retryBlocked(j) || j.sent() < lim.maxAttempts {
		return ""
	}
	now := s.Clock.Now()
	for _, a := range slices.Backward(j.Attempts) {
		if !a.Sent {
			continue
		}
		at := a.StartedAt
		if a.FinishedAt != nil {
			at = *a.FinishedAt
		}
		if t, ok := triageledger.ParseTime(at); ok && t.Add(time.Hour).After(now) {
			return iso(t.Add(time.Hour))
		}
		break
	}
	return ""
}

func recentSend(a attempt, now time.Time) bool {
	t, ok := triageledger.ParseTime(a.StartedAt)
	return a.Sent && (!ok || now.Sub(t) <= time.Hour)
}

func recentSends(j job, now time.Time) int {
	n := 0
	for _, a := range j.Attempts {
		if recentSend(a, now) {
			n++
		}
	}
	return n
}

func hourlyRetry(jobs []job, now time.Time) string {
	var oldest *time.Time
	for _, j := range jobs {
		for _, a := range j.Attempts {
			if t, ok := triageledger.ParseTime(a.StartedAt); ok && recentSend(a, now) && (oldest == nil || t.Before(*oldest)) {
				oldest = &t
			}
		}
	}
	if oldest == nil {
		return db.IsoIn(3600)
	}
	return iso(oldest.Add(time.Hour))
}

func (s *Service) AutoKick(ctx context.Context, kind, from, to string) {
	wait := s.autoSend(ctx, kind, from, to)
	if wait == 0 {
		return
	}
	key := kind + "|" + from + "|" + to
	s.retryMu.Lock()
	pending := s.retryPending[key]
	if s.retryPending == nil {
		s.retryPending = map[string]bool{}
	}
	s.retryPending[key] = true
	s.retryMu.Unlock()
	if pending {
		return
	}
	s.Spawn(func(ctx context.Context) {
		err := s.Clock.Sleep(ctx, wait)
		s.retryMu.Lock()
		delete(s.retryPending, key)
		s.retryMu.Unlock()
		if err == nil {
			s.autoSend(ctx, kind, from, to)
		}
	})
}

func (s *Service) autoSend(ctx context.Context, kind, from, to string) time.Duration {
	if !slices.Contains(autoKinds, kind) {
		return 0
	}
	cfg, lim, ok := s.settings()
	if !ok || !cfg.ChangelogTranslate.Enabled || !cfg.ChangelogTranslate.Auto {
		return 0
	}
	reply := s.Lookup(ctx, localHost, kind, from, to)
	if !reply.Found || targets[lim.lang] == "" {
		return 0
	}
	var view map[string]any
	var send *sending
	s.locked(ctx, func(st store) { view, send = s.decide(ctx, st, planInput(kind, lim, reply.Sections)) })
	if send != nil {
		s.enqueue(send)
		return 0
	}
	if view["error_kind"] != "budget" {
		return 0
	}
	switch view["error"] {
	case "in_flight":
		return retryFloor
	case "hourly":
		at, _ := view["retry_after"].(string)
		if t, ok := triageledger.ParseTime(at); ok {
			return max(t.Sub(s.Clock.Now()), retryFloor)
		}
	}
	return 0
}
