package stateview

import (
	"context"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/botstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"runtime"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

const localHost = "local"

type SleepMarker struct {
	At      string
	Minutes int64
}

type Config struct {
	CreateRequestIDs map[string]string
	AutoLowPriority  func(botID string, role *string) bool
	Identities       any
}

type Top struct {
	DaemonSeq        uint64
	RestartBatch     any
	CLIUpdates       any
	UpdateChains     any
	CodexReset       any
	HerdrUpdates     any
	DeployWait       any
	DefaultConnected bool
	HerdrSession     string
	Hosts            any
}

type Sources interface {
	Config(ctx context.Context) (Config, error)
	Connected() bool
	Asleep(ctx context.Context) map[string]SleepMarker
	Previews(ctx context.Context) (map[string]any, error)
	LimitHits(ctx context.Context, bots []db.Bot) map[string]quota.LimitHit
	StaleHosts() map[string]bool
	LocalShimStale(botID string, hasRun bool) bool
	BotConnected(ctx context.Context, bot db.Bot, host string) bool
	RunValue(ctx context.Context, bot db.Bot, run *db.Run, last *cacheclock.LastTurn) (any, error)
	PolicyRevNow(bot db.Bot, rolePolicy map[string]any, isShare bool) (string, bool)
	LaunchStale(bot db.Bot, run db.Run) bool
	Deferred(botID string) bool
	LowPriority(botID string) any
	ClusterNames(projectID string, bots []db.Bot, runs map[string]db.Run) map[string]string
	Turbo(ctx context.Context, bot db.Bot, run *db.Run) (effectiveModel, state any)
	GitHub(ctx context.Context, projectID string) any
	Top(ctx context.Context) (Top, error)
}

type Builder struct {
	Store   *db.CoreStore
	Sources Sources
}

func Lamp(connected bool, run *db.Run) string {
	if !connected {
		return "disconnected"
	}
	if run == nil {
		return "offline"
	}
	switch run.State {
	case "starting":
		return "starting"
	case "stopping":
		return "stopping"
	case "stopped", "exited":
		return "offline"
	}
	switch run.AgentStatus {
	case "idle", "working", "blocked":
		return run.AgentStatus
	}
	return "unknown"
}

func RolePolicyDrifted(runtimePolicy *string, projectID, host, mode string, role *string) bool {
	r := ""
	if role != nil {
		r = *role
	}
	if runtimePolicy != nil {
		return *runtimePolicy != fmt.Sprintf("%s:%s:%s:%s", projectID, host, mode, r)
	}
	return !(mode == "parent_child" && r == "")
}

func AsleepJSON(marker *SleepMarker, run *db.Run) any {
	if run != nil && run.State != "stopping" {
		return nil
	}
	if marker == nil {
		return nil
	}
	return map[string]any{"since": marker.At, "idle_minutes": marker.Minutes}
}

func RolePolicy(p db.Project) map[string]any {
	if v, err := serdejson.DecodeAny(p.RolePolicyJSON); err == nil {
		if m, ok := v.(map[string]any); ok {
			return m
		}
	}
	return map[string]any{}
}

func botArgs(b db.Bot) []any {
	if v, err := serdejson.DecodeAny(b.ArgsJSON); err == nil {
		if list, ok := v.([]any); ok {
			for _, x := range list {
				if _, isStr := x.(string); !isStr {
					return []any{}
				}
			}
			return list
		}
	}
	return []any{}
}

func botEnv(b db.Bot) map[string]any {
	if v, err := serdejson.DecodeAny(b.EnvJSON); err == nil {
		if m, ok := v.(map[string]any); ok {
			for _, x := range m {
				if _, isStr := x.(string); !isStr {
					return map[string]any{}
				}
			}
			return m
		}
	}
	return map[string]any{}
}

func optStr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func optInt(n *int64) any {
	if n == nil {
		return nil
	}
	return *n
}

func Platform() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

func (b Builder) StateJSON(ctx context.Context) (map[string]any, error) {
	src := b.Sources
	cfg, err := src.Config(ctx)
	if err != nil {
		return nil, err
	}
	connected := src.Connected()
	var rs rows
	if err := b.Store.Read(func(q db.CoreConn) error {
		var err error
		rs, err = readRows(ctx, q)
		return err
	}); err != nil {
		return nil, err
	}
	asleep := src.Asleep(ctx)
	previews, err := src.Previews(ctx)
	if err != nil {
		return nil, err
	}
	shareProfiles, err := core.Profiles(ctx, b.Store)
	if err != nil {
		return nil, err
	}
	sharing, err := core.SharedIDs(ctx, b.Store)
	if err != nil {
		return nil, err
	}
	limitHits := src.LimitHits(ctx, rs.bots)
	staleHosts := src.StaleHosts()
	runs := rs.runs
	allRuns := make(map[string]db.Run, len(runs))
	for k, v := range runs {
		allRuns[k] = v
	}
	projects := make([]any, 0, len(rs.projects))
	for _, p := range rs.projects {
		rolePolicy := RolePolicy(p)
		var clusters map[string]string
		if p.Mode == "expert" {
			clusters = src.ClusterNames(p.ID, rs.bots, allRuns)
		}
		bl := []any{}
		for _, bot := range rs.bots {
			if bot.ProjectID != p.ID {
				continue
			}
			v, err := b.botJSON(ctx, botInputs{
				p: p, bot: bot, cfg: cfg, rolePolicy: rolePolicy, runs: runs, rs: rs,
				shareProfiles: shareProfiles, sharing: sharing, limitHits: limitHits, staleHosts: staleHosts,
				previews: previews, asleep: asleep, clusters: clusters,
			})
			if err != nil {
				return nil, err
			}
			bl = append(bl, v)
		}
		var deputy any
		if p.DeputyBotID != nil {
			deputy = map[string]any{"bot_id": *p.DeputyBotID, "after_sec": optInt(p.DeputyAfterSec)}
		}
		projects = append(projects, map[string]any{
			"id": p.ID, "path": p.Path, "label": p.Label, "host": p.Host, "mode": p.Mode,
			"workspace_id":        optStr(p.WorkspaceID),
			"handed_off_to":       optStr(p.HandedOffTo),
			"role_policy":         rolePolicy,
			"deputy":              deputy,
			"specialist_dispatch": p.SpecialistDispatch != 0,
			"github":              src.GitHub(ctx, p.ID),
			"bots":                bl,
		})
	}
	top, err := src.Top(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"daemon_seq":        top.DaemonSeq,
		"restart_batch":     top.RestartBatch,
		"cli_updates":       top.CLIUpdates,
		"update_chains":     top.UpdateChains,
		"codex_reset":       top.CodexReset,
		"herdr_updates":     top.HerdrUpdates,
		"deploy_wait":       top.DeployWait,
		"connected":         connected,
		"default_connected": top.DefaultConnected,
		"herdr_session":     top.HerdrSession,
		"platform":          Platform(),
		"hosts":             top.Hosts,
		"identities":        cfg.Identities,
		"projects":          projects,
	}, nil
}

type botInputs struct {
	p             db.Project
	bot           db.Bot
	cfg           Config
	rolePolicy    map[string]any
	runs          map[string]db.Run
	rs            rows
	shareProfiles map[string]string
	sharing       map[string]bool
	limitHits     map[string]quota.LimitHit
	staleHosts    map[string]bool
	previews      map[string]any
	asleep        map[string]SleepMarker
	clusters      map[string]string
}

func (b Builder) botJSON(ctx context.Context, in botInputs) (map[string]any, error) {
	src := b.Sources
	bot, p := in.bot, in.p
	var run *db.Run
	if r, ok := in.runs[bot.ID]; ok {
		run = &r
		delete(in.runs, bot.ID)
	}
	profile, isShare := in.shareProfiles[bot.ID]
	recorded, hasRev := in.rs.policyRevs[bot.ID]
	policyDrift := false
	if hasRev {
		if now, known := src.PolicyRevNow(bot, in.rolePolicy, isShare); known {
			policyDrift = now != recorded
		}
	}
	var shimStale bool
	if p.Host == localHost {
		shimStale = src.LocalShimStale(bot.ID, run != nil)
	} else {
		shimStale = in.staleHosts[p.Host]
	}
	botConnected := src.BotConnected(ctx, bot, p.Host)
	var last *cacheclock.LastTurn
	if lt, ok := in.rs.lastTurns[bot.ID]; ok {
		last = &lt
	}
	runV, err := src.RunValue(ctx, bot, run, last)
	if err != nil {
		return nil, err
	}
	var hit *quota.LimitHit
	if h, ok := in.limitHits[bot.ID]; ok {
		hit = &h
	}
	var runtimePolicy *string
	if run != nil {
		runtimePolicy = run.RuntimeRolePolicy
	}
	runDrift := run != nil && RolePolicyDrifted(runtimePolicy, p.ID, p.Host, p.Mode, bot.Role)
	urlPending := p.Host != localHost && run != nil && run.DaemonURLInjected == 0
	name := bot.Name
	if bot.ManagedBy == "child" {
		name = reconcile.ShortChildName(p.Label, bot.Name)
	}
	var createRequestID any
	if id, ok := in.cfg.CreateRequestIDs[bot.ID]; ok {
		createRequestID = id
	}
	var override any
	if bot.RuntimeOverrideJSON != nil {
		if v, err := serdejson.DecodeAny(*bot.RuntimeOverrideJSON); err == nil {
			override = v
		}
	}
	deferred := src.Deferred(bot.ID)
	agentName := reconcile.AgentName(p.Label, bot.ID)
	if run != nil && run.AgentName != nil {
		agentName = *run.AgentName
	}
	var shareProfile any
	if isShare {
		shareProfile = profile
	}
	var marker *SleepMarker
	if m, ok := in.asleep[bot.ID]; ok {
		marker = &m
	}
	var queued any
	if t, ok := in.rs.queued[bot.ID]; ok {
		queued = t
	}
	var readMark any
	if m, ok := in.rs.marks[bot.ID]; ok {
		readMark = MarkJSON(m)
	}
	var cluster any
	if c, ok := in.clusters[bot.ID]; ok {
		cluster = c
	}
	autoLow := false
	if in.cfg.AutoLowPriority != nil {
		autoLow = in.cfg.AutoLowPriority(bot.ID, bot.Role)
	}
	effectiveModel, turboState := src.Turbo(ctx, bot, run)
	return map[string]any{
		"effective_model":     effectiveModel,
		"turbo":               turboState,
		"id":                  bot.ID,
		"project_id":          bot.ProjectID,
		"name":                name,
		"kind":                bot.Kind,
		"role":                optStr(bot.Role),
		"runtime_role_policy": optStr(runtimePolicy),
		"daemon_url_pending":  urlPending,
		"role_pending":        shimStale || policyDrift || urlPending || runDrift,
		"model":               optStr(bot.Model),
		"effort":              optStr(bot.Effort),
		"fast":                bot.Fast == 1,
		"persona":             optStr(bot.Persona),
		"args":                botArgs(bot),
		"autostart":           bot.Autostart == 1,
		"inject_hooks":        bot.InjectHooks == 1,
		"auto_approve":        bot.AutoApprove == 1,
		"identity":            optStr(bot.Identity),
		"env":                 botEnv(bot),
		"herdr_session":       optStr(bot.HerdrSession),
		"managed_by":          bot.ManagedBy,
		"parent_bot_id":       optStr(bot.ParentBotID),
		"create_request_id":   createRequestID,
		"primary":             bot.IsPrimary == 1,
		"limit_hit":           botstatus.LimitHitValue(bot, hit),
		"primary_position":    bot.PrimaryPosition,
		"manager_use":         bot.ManagerUse == 1,
		"track":               optStr(bot.Track),
		"runtime_override":    override,
		"needs_restart":       run != nil && src.LaunchStale(bot, *run) && !deferred,
		"live_apply_deferred": deferred,
		"cwd":                 optStr(bot.Cwd),
		"share_profile":       shareProfile,
		"share_enabled":       in.sharing[bot.ID],
		"agent_name":          agentName,
		"run":                 runV,
		"preview":             in.previews[bot.ID],
		"asleep":              AsleepJSON(marker, run),
		"queued_turn":         queued,
		"lamp":                Lamp(botConnected, run),
		"unread":              in.rs.unread[bot.ID],
		"read_mark":           readMark,
		"auto_low_priority":   autoLow,
		"low_priority":        src.LowPriority(bot.ID),
		"policy_pending":      policyDrift || runDrift,
		"cluster":             cluster,
		"scheduled":           in.rs.scheduled[bot.ID],
	}, nil
}
