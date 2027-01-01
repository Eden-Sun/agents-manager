package stateview

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type VoiceCalls interface {
	VoiceCall(ctx context.Context, bot db.Bot, host string, shared bool) map[string]any
}

type botFacts struct {
	rolePolicy   map[string]any
	recordedRev  string
	hasRev       bool
	shareBot     bool
	shareEnabled bool
	hostStale    bool
	cluster      any
	parent       *parentRunState
}

type parentRunState struct {
	host string
	run  *db.Run
}

func parentRunsOf(bots []db.Bot, projects []db.Project, runs map[string]db.Run) map[string]parentRunState {
	hosts := make(map[string]string, len(projects))
	for _, p := range projects {
		hosts[p.ID] = p.Host
	}
	out := make(map[string]parentRunState, len(bots))
	for _, bot := range bots {
		host, ok := hosts[bot.ProjectID]
		if !ok {
			continue
		}
		st := parentRunState{host: host}
		if r, ok := runs[bot.ID]; ok {
			st.run = &r
		}
		out[bot.ID] = st
	}
	return out
}

func parentOf(parents map[string]parentRunState, bot db.Bot) *parentRunState {
	if bot.ParentBotID == nil {
		return nil
	}
	st, ok := parents[*bot.ParentBotID]
	if !ok {
		return nil
	}
	return &st
}

func unrecordedAdoptedChild(bot db.Bot, run *db.Run) bool {
	return bot.ManagedBy == "child" && run.Adopted != 0 && run.RuntimeRolePolicy == nil
}

func daemonURLPending(host string, bot db.Bot, run *db.Run, parent *parentRunState) bool {
	if host == localHost || run == nil {
		return false
	}
	if run.Adopted == 0 {
		return run.DaemonURLInjected == 0
	}
	if bot.ManagedBy != "child" || parent == nil {
		return false
	}
	return parent.host != localHost && parent.run != nil && parent.run.Adopted == 0 && parent.run.DaemonURLInjected == 0
}

func (b Builder) sharedBotFields(ctx context.Context, p db.Project, bot db.Bot, run *db.Run, f botFacts) map[string]any {
	src := b.Sources
	policyDrift := false
	if f.hasRev {
		if now, known := src.PolicyRevNow(ctx, bot, f.rolePolicy, f.shareBot); known {
			policyDrift = now != f.recordedRev
		}
	}
	shimStale := f.hostStale
	if p.Host == localHost {
		shimStale = src.LocalShimStale(bot.ID, run != nil)
	}
	var runtimePolicy *string
	if run != nil {
		runtimePolicy = run.RuntimeRolePolicy
	}
	runDrift := run != nil && !unrecordedAdoptedChild(bot, run) && RolePolicyDrifted(runtimePolicy, p.ID, p.Host, p.Mode, bot.Role)
	urlPending := daemonURLPending(p.Host, bot, run, f.parent)
	name := bot.Name
	if bot.ManagedBy == "child" {
		name = reconcile.ShortChildName(p.Label, bot.Name)
	}
	var override any
	if bot.RuntimeOverrideJSON != nil {
		if v, err := serdejson.DecodeAny(*bot.RuntimeOverrideJSON); err == nil {
			override = v
		}
	}
	deferred := src.Deferred(bot.ID)
	effectiveModel, turboState := src.Turbo(ctx, bot, run)
	fields := map[string]any{
		"effective_model":     effectiveModel,
		"turbo":               turboState,
		"name":                name,
		"role":                optStr(bot.Role),
		"track":               optStr(bot.Track),
		"manager_use":         bot.ManagerUse == 1,
		"primary":             bot.IsPrimary == 1,
		"primary_position":    bot.PrimaryPosition,
		"model":               optStr(bot.Model),
		"effort":              optStr(bot.Effort),
		"fast":                bot.Fast == 1,
		"identity":            optStr(bot.Identity),
		"persona":             optStr(bot.Persona),
		"args":                botArgs(bot),
		"autostart":           bot.Autostart == 1,
		"inject_hooks":        bot.InjectHooks == 1,
		"auto_approve":        bot.AutoApprove == 1,
		"env":                 botEnv(bot),
		"managed_by":          bot.ManagedBy,
		"parent_bot_id":       optStr(bot.ParentBotID),
		"runtime_override":    override,
		"runtime_role_policy": optStr(runtimePolicy),
		"daemon_url_pending":  urlPending,
		"role_pending":        shimStale || policyDrift || urlPending || runDrift,
		"policy_pending":      policyDrift || runDrift,
		"needs_restart":       run != nil && src.LaunchStale(bot, *run) && !deferred,
		"live_apply_deferred": deferred,
		"cluster":             f.cluster,
		"share_enabled":       f.shareEnabled,
	}
	if v, ok := src.(VoiceCalls); ok {
		if call := v.VoiceCall(ctx, bot, p.Host, f.shareBot); call != nil {
			fields["voice_call"] = call
		} else {
			fields["voice_call"] = nil
		}
	}
	return fields
}
