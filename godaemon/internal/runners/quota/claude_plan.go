package quota

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	ClaudeUsageRefresh       = 10 * time.Minute
	ClaudeRetryAfterFailure  = 5 * time.Minute
	ClaudeRetryWhenLoggedOut = 30 * time.Minute
)

type ProbeEvidence struct {
	CLISaysLoggedOut   bool
	ReportedStatusline bool
	HasLiveRun         bool
	CoolingDown        bool
}

func ShouldProbeIdentity(e ProbeEvidence) bool { return !e.CoolingDown }

func failureDelay(f claudeFailure, reportedStatusline, hasLiveRun bool) time.Duration {
	if f.cliSaysLoggedOut && !reportedStatusline && !hasLiveRun {
		return ClaudeRetryWhenLoggedOut
	}
	return growingDelay(f.failures, ClaudeRetryAfterFailure)
}

func SkipUsageProbe(loginKnown, usageFresh bool) bool { return loginKnown && usageFresh }

type claudeFailure struct {
	at               time.Time
	cliSaysLoggedOut bool
	failures         int
}

type ClaudeProbeState struct {
	mu        sync.Mutex
	failures  map[string]claudeFailure
	usageSeen map[string]time.Time
	now       func() time.Time
}

func NewClaudeProbeState(now func() time.Time) *ClaudeProbeState {
	if now == nil {
		now = time.Now
	}
	return &ClaudeProbeState{failures: map[string]claudeFailure{}, usageSeen: map[string]time.Time{}, now: now}
}

func (s *ClaudeProbeState) MarkUsageSeen(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usageSeen[key] = s.now()
}

func (s *ClaudeProbeState) UsageFresh(key string) bool { return s.UsageFreshAt(key, s.now()) }

func (s *ClaudeProbeState) UsageFreshAt(key string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.usageSeen[key]
	return ok && sinceSat(now, t) < ClaudeUsageRefresh
}

func sinceSat(now, t time.Time) time.Duration {
	if d := now.Sub(t); d > 0 {
		return d
	}
	return 0
}

func (s *ClaudeProbeState) CoolingDown(key string, reportedStatusline, hasLiveRun bool) bool {
	return s.CoolingDownAt(key, reportedStatusline, hasLiveRun, s.now())
}

func (s *ClaudeProbeState) CoolingDownAt(key string, reportedStatusline, hasLiveRun bool, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.failures[key]
	if !ok {
		return false
	}
	if sinceSat(now, f.at) < failureDelay(f, reportedStatusline, hasLiveRun) {
		return true
	}
	return false
}

func (s *ClaudeProbeState) Park(key string, cliSaysLoggedOut bool) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := claudeFailure{at: s.now(), cliSaysLoggedOut: cliSaysLoggedOut, failures: s.failures[key].failures + 1}
	s.failures[key] = f
	return failureDelay(f, false, false)
}

func (s *ClaudeProbeState) Unpark(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failures, key)
}

func keyOfHost(key, host string) bool {
	if host == qm.LocalHost {
		return !strings.Contains(key, "/")
	}
	rest, ok := strings.CutPrefix(key, host)
	return ok && strings.HasPrefix(rest, "/")
}

func (s *ClaudeProbeState) ForgetHost(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.failures {
		if keyOfHost(k, host) {
			delete(s.failures, k)
		}
	}
	for k := range s.usageSeen {
		if keyOfHost(k, host) {
			delete(s.usageSeen, k)
		}
	}
}

func (s *ClaudeProbeState) UnparkIdentity(host, name string, sharesDefault bool) {
	s.Unpark(qm.QuotaKey(host, "claude:"+name))
	if sharesDefault {
		s.Unpark(qm.QuotaKey(host, "claude"))
	}
}

func SkipDisabled(disabled []string, live map[string]struct{}, name string) bool {
	for _, d := range disabled {
		if d == name {
			_, running := live[name]
			return !running
		}
	}
	return false
}

func SkipDisabledDefault(disabled []string, live map[string]struct{}, names []string, unnamedBotRunning bool) bool {
	if len(names) == 0 || unnamedBotRunning {
		return false
	}
	for _, n := range names {
		if !SkipDisabled(disabled, live, n) {
			return false
		}
	}
	return true
}

const sqlUnnamedClaudeRunning = `SELECT COUNT(*) FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id
          WHERE r.state IN ('starting','running','stopping') AND p.host = ? AND b.deleted_at IS NULL
            AND b.kind = 'claude'
            AND TRIM(COALESCE(CASE WHEN r.runtime_identity IS NULL THEN b.identity ELSE r.runtime_identity END, '')) = ''`

func UnnamedClaudeRunning(ctx context.Context, conn db.CoreConn, host string) bool {
	rows, err := conn.QueryContext(ctx, sqlUnnamedClaudeRunning, host)
	if err != nil {
		return true
	}
	defer rows.Close()
	var n int64
	if !rows.Next() || rows.Scan(db.StrictDests(&n)...) != nil || rows.Err() != nil {
		return true
	}
	return n > 0
}

type ClaudeTarget struct {
	Key       string
	Account   *string
	Env       map[string]string
	Names     []string
	Evidence  ProbeEvidence
	LoginOnly bool
}

type ClaudePlanInput struct {
	Host           string
	Home           string
	Identities     []tools.Identity
	Logins         map[string]tools.IdentityInfo
	Live           map[string]struct{}
	Off            []string
	UnnamedRunning bool
	StatuslineKeys map[string]struct{}
}

func (i ClaudePlanInput) loggedOut(name string) bool {
	info, ok := i.Logins[name]
	return ok && info.LoggedIn != nil && !*info.LoggedIn
}

func PlanClaudeTargets(i ClaudePlanInput, cooling func(key string, reportedStatusline, hasLiveRun bool) bool) []ClaudeTarget {
	var bareNames []string
	var rest []ClaudeTarget
	for _, id := range i.Identities {
		if id.Kind != "claude" {
			continue
		}
		env := map[string]string{}
		for k, v := range id.Env {
			env[k] = config.ExpandHome(v, i.Home)
		}
		sharesDefault := qm.IdentitySharesDefault("claude", id.Env)
		if sharesDefault && len(id.Env) == 0 {
			bareNames = append(bareNames, id.Name)
			continue
		}
		if SkipDisabled(i.Off, i.Live, id.Name) {
			slog.Debug("identity is disabled and idle; skipping its quota probe", "host", i.Host, "identity", id.Name)
			continue
		}
		key := "claude:" + id.Name
		full := qm.QuotaKey(i.Host, key)
		_, statusline := i.StatuslineKeys[full]
		_, live := i.Live[id.Name]
		e := ProbeEvidence{CLISaysLoggedOut: i.loggedOut(id.Name), ReportedStatusline: statusline, HasLiveRun: live, CoolingDown: cooling(full, statusline, live)}
		if !ShouldProbeIdentity(e) {
			slog.Debug("identity probe is cooling down after a failure; skipping", "host", i.Host, "identity", id.Name)
			continue
		}
		name := id.Name
		rest = append(rest, ClaudeTarget{Key: key, Account: &name, Env: env, Names: []string{id.Name}, Evidence: e, LoginOnly: sharesDefault})
	}
	var targets []ClaudeTarget
	if SkipDisabledDefault(i.Off, i.Live, bareNames, i.UnnamedRunning) {
		slog.Debug("the default account's identities are all disabled and idle; skipping its quota probe", "host", i.Host, "identities", bareNames)
	} else {
		full := qm.QuotaKey(i.Host, "claude")
		_, statusline := i.StatuslineKeys[full]
		live := i.UnnamedRunning
		loggedOut := false
		for _, n := range bareNames {
			if _, ok := i.Live[n]; ok {
				live = true
			}
			if i.loggedOut(n) {
				loggedOut = true
			}
		}
		e := ProbeEvidence{CLISaysLoggedOut: loggedOut, ReportedStatusline: statusline, HasLiveRun: live, CoolingDown: cooling(full, statusline, live)}
		if ShouldProbeIdentity(e) {
			var account *string
			if len(bareNames) > 0 {
				a := bareNames[0]
				account = &a
			}
			targets = append(targets, ClaudeTarget{Key: "claude", Account: account, Env: map[string]string{}, Names: bareNames, Evidence: e})
		} else {
			slog.Debug("default-account probe is cooling down after a failure; skipping", "host", i.Host)
		}
	}
	return append(targets, rest...)
}

func ForcedClaudeTarget(targets []ClaudeTarget, account *string) (ClaudeTarget, bool) {
	bare := func() (ClaudeTarget, bool) {
		for _, t := range targets {
			if t.Key == "claude" {
				return t, true
			}
		}
		return ClaudeTarget{}, false
	}
	if account == nil {
		return bare()
	}
	for _, t := range targets {
		for _, n := range t.Names {
			if n == *account {
				if t.LoginOnly {
					return bare()
				}
				return t, true
			}
		}
	}
	return ClaudeTarget{}, false
}

func ClaudeProbeCommand(bin string, env map[string]string, withUsage bool) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		if tools.ValidEnvName(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var pfx strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&pfx, "%s=%s ", k, herdr.ShQuote(env[k]))
	}
	pfx.WriteString("CLAUDE_CODE_MCP_STARTUP_WAIT_MS=0 CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=1 CLAUDE_CODE_RESTORE_CONFIG_FROM_BACKUP=1 ")
	p := pfx.String()
	b := herdr.ShQuote(bin)
	auth := strings.Join(tools.ClaudeLoginArgs, " ")
	usage := "rc=0; "
	if withUsage {
		usage = fmt.Sprintf("%s%s -p '/usage' --output-format stream-json --verbose </dev/null 2>/dev/null | grep -m1 usage_report || %s%s -p '/usage' </dev/null 2>&1; rc=$?; ", p, b, p, b)
	}
	return fmt.Sprintf("printf '\\nAM_AUTH_%%s\\n' BEGIN; %s%s %s </dev/null 2>&1; printf '\\nAM_AUTH_%%s\\n' END; %sprintf '\\nAM_USAGE_%%s=%%s\\n' DONE \"$rc\"", p, b, auth, usage)
}

func LoginExpiryDecision(loggedIn *bool, auth string) (bool, *int64) {
	if loggedIn == nil {
		return false, nil
	}
	if !*loggedIn {
		return true, nil
	}
	return true, tools.ReadLoginExpiresAt("claude", auth)
}
