package observewire

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/resumecontext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	sqlRecordRuntime = "UPDATE runs SET runtime_model = COALESCE(?, runtime_model), runtime_effort = COALESCE(?, runtime_effort) WHERE id = ? AND state IN ('starting','running')"
	sqlRecordStatus  = "UPDATE runs SET status_json = ? WHERE id = ?"
)

type MessageEvents interface {
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	EmitTurn(ctx context.Context, turn ports.TurnID)
}

type ContextLoss interface {
	ContextLost(ctx context.Context, bot db.Bot, why string, failedSession *string) error
	RetireContextLost(ctx context.Context, bot ports.BotID, session string)
}

type ResumeNudges interface {
	Poke(bot string)
}

type HostHomes interface {
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type ChildRuntime interface {
	Follow(ctx context.Context, bot ports.BotID, model, effort *string) error
}

type AgyWindow interface {
	AgyContextWindow(ctx context.Context) uint64
}

type TranscriptDeps struct {
	Clients    RunClients
	Roots      RootDeps
	Homes      HostHomes
	Exec       ports.HostExecPort
	Probe      ports.PaneProbe
	Sink       ports.EventSink
	Messages   MessageEvents
	Loss       ContextLoss
	Queue      QueueFlusher
	Nudges     ResumeNudges
	Child      ChildRuntime
	CacheClock *cacheclock.Clock
	Agy        AgyWindow
}

type transcriptHost struct{ d TranscriptDeps }

func NewTranscriptHost(d TranscriptDeps) transcript.Host { return transcriptHost{d: d} }

func (h transcriptHost) store() *db.CoreStore { return h.d.Roots.Store }

func (h transcriptHost) bot(ctx context.Context, id string) (*db.Bot, error) {
	var bot *db.Bot
	err := h.store().Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	if err == nil && bot == nil {
		err = fmt.Errorf("bot `%s` is gone", id)
	}
	return bot, err
}

func (h transcriptHost) run(ctx context.Context, id string) (*db.Run, error) {
	var run *db.Run
	err := h.store().Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, id)
		return err
	})
	if err == nil && run == nil {
		err = fmt.Errorf("run `%s` is gone", id)
	}
	return run, err
}

func (h transcriptHost) hostHome(ctx context.Context, host string) (string, error) {
	if host == hostexec.LocalHost {
		if home := h.d.Roots.Identities.LocalHome(); home != "" {
			return home, nil
		}
		return "", fmt.Errorf("the daemon's HOME is unknown")
	}
	fence, err := h.d.Clients.Hosts.Fence(ctx, host)
	if err != nil {
		return "", err
	}
	if fence == nil {
		return "", fmt.Errorf("unknown host `%s`", host)
	}
	return h.d.Homes.Home(ctx, *fence)
}

func (h transcriptHost) MessageAdded(ctx context.Context, botID string, messageID string) {
	var m *db.Message
	err := h.store().Read(func(q db.CoreConn) (err error) {
		m, err = db.Fetch[db.Message](ctx, q, messageID)
		return err
	})
	if err != nil || m == nil {
		warnOn("transcript: message_added not emitted", err, "message", messageID)
		return
	}
	h.d.Messages.EmitMessageAdded(ctx, botID, *m)
}

func (h transcriptHost) TurnUpdated(ctx context.Context, turnID string) {
	h.d.Messages.EmitTurn(ctx, turnID)
}

func (h transcriptHost) ConsumeResume(ctx context.Context, bot transcript.BotRow, run transcript.RunRow, sessionID string) error {
	if run.ResumeSessionID == nil {
		return nil
	}
	expected := *run.ResumeSessionID
	latest := bot.Kind == "grok" && expected == "-1"
	consumed := false
	if err := h.store().Write(ctx, func(q db.CoreConn) (err error) {
		consumed, err = transcript.ConsumeResume(ctx, q, bot, run, sessionID)
		return err
	}); err != nil || !consumed {
		return err
	}
	fresh, err := h.run(ctx, run.ID)
	if err != nil {
		return err
	}
	if fresh.ResumeOutcome != nil && *fresh.ResumeOutcome == "mismatch" {
		if err := resumecontext.Invalidate(ctx, h.store(), run.ID, sessionID); err != nil {
			return err
		}
		full, err := h.bot(ctx, bot.ID)
		if err != nil {
			return err
		}
		var lost *string
		if !latest {
			lost = &expected
		}
		if err := h.d.Loss.ContextLost(ctx, *full, "resume_mismatch", lost); err != nil {
			return err
		}
	} else {
		h.d.Loss.RetireContextLost(ctx, bot.ID, expected)
	}
	h.d.Queue.ScheduleFlushQueued(bot.ID)
	h.d.Nudges.Poke(bot.ID)
	return nil
}

func (h transcriptHost) SiteFor(ctx context.Context, bot transcript.BotRow, _ transcript.RunRow) (transcript.Site, bool, error) {
	host, err := h.d.Roots.botHost(ctx, bot.ID)
	if err != nil {
		return transcript.Site{}, false, err
	}
	fence, err := h.d.Clients.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		return transcript.Site{}, false, err
	}
	return transcript.Site{Host: host, Fence: *fence, Files: h.d.Roots.Files, Exec: h.d.Exec}, true, nil
}

func (h transcriptHost) GrokHome(ctx context.Context, bot transcript.BotRow) (string, error) {
	full, err := h.bot(ctx, bot.ID)
	if err != nil {
		return "", err
	}
	host, err := h.d.Roots.botHost(ctx, bot.ID)
	if err != nil {
		return "", err
	}
	home := ""
	if host == hostexec.LocalHost {
		home = h.d.Roots.Identities.LocalHome()
	} else if home, err = h.hostHome(ctx, host); err != nil {
		return "", err
	}
	return setup.GrokHome(botEnv(*full), home), nil
}

func (h transcriptHost) AgyHome(ctx context.Context, bot transcript.BotRow, run transcript.RunRow) (string, bool, error) {
	host, err := h.d.Roots.botHost(ctx, bot.ID)
	if err != nil {
		return "", false, err
	}
	identity := run.RuntimeIdentity
	if identity == nil {
		identity = bot.Identity
	}
	identityHome, hasIdentityHome := "", false
	if identity != nil {
		if name := strings.TrimSpace(*identity); name != "" {
			if id := h.d.Roots.Identities.ForHost(ctx, host, name); id != nil && id.Kind == "agy" {
				identityHome, hasIdentityHome = tools.AgyIdentityHome(id.Env)
			}
		}
	}
	base, err := h.hostHome(ctx, host)
	if err != nil {
		slog.Debug("agy transcript: home unknown", "host", host, "error", err)
		return "", false, nil
	}
	if hasIdentityHome {
		return config.ExpandHome(identityHome, base), true, nil
	}
	return base, true, nil
}

func (h transcriptHost) ClaudeRoots(ctx context.Context, bot transcript.BotRow, run transcript.RunRow) ([]string, error) {
	full, err := h.bot(ctx, bot.ID)
	if err != nil {
		return nil, err
	}
	host, err := h.d.Roots.botHost(ctx, bot.ID)
	if err != nil {
		return nil, err
	}
	home, homeErr := h.hostHome(ctx, host)
	var roots []string
	if homeErr == nil {
		if full.Model != nil && muse.IsMetaClaudeBot(full.Kind, *full.Model) {
			roots = append(roots, muse.ClaudeAPIConfigDir(home))
		}
		if v := strings.TrimSpace(botEnv(*full)["CLAUDE_CONFIG_DIR"]); v != "" {
			roots = append(roots, config.ExpandHome(v, home))
		}
		identity := run.RuntimeIdentity
		if identity == nil {
			identity = bot.Identity
		}
		dir := home + "/.claude"
		if identity != nil {
			if name := strings.TrimSpace(*identity); name != "" {
				if id := h.d.Roots.Identities.ForHost(ctx, host, name); id != nil {
					if v, ok := id.Env["CLAUDE_CONFIG_DIR"]; ok {
						dir = config.ExpandHome(v, home)
					}
				}
			}
		}
		roots = append(roots, dir, strings.TrimRight(home, "/")+"/.claude")
	}
	seen := map[string]bool{}
	out := roots[:0]
	for _, r := range roots {
		if strings.TrimSpace(r) != "" && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out, nil
}

func (h transcriptHost) HerdrSession(ctx context.Context, run transcript.RunRow) (string, bool) {
	if run.PaneID == nil {
		return "", false
	}
	client, err := h.d.Clients.For(ctx, db.Run{ID: run.ID, BotID: run.BotID, HerdrSession: run.HerdrSession})
	if err != nil {
		return "", false
	}
	pane := *run.PaneID
	var candidates []string
	if run.AgentName != nil {
		if name := strings.TrimSpace(*run.AgentName); name != "" {
			candidates = append(candidates, name)
		}
	}
	for _, target := range append(candidates, pane) {
		agent, err := client.herdr.AgentGet(ctx, client.fence, client.session, target)
		if err != nil || agent == nil {
			continue
		}
		if agent.PaneID != pane || (agent.Kind != "" && kinds.Harness(agent.Kind) != "claude") {
			continue
		}
		s := agent.AgentSession
		if s == nil || (s.Kind != nil && *s.Kind != "id") {
			continue
		}
		if sid := strings.TrimSpace(s.Value); sid != "" && transcript.ValidSessionID(sid) {
			return sid, true
		}
	}
	return "", false
}

func (h transcriptHost) PanePIDs(ctx context.Context, run transcript.RunRow) ([]int32, error) {
	if run.PaneID == nil {
		return nil, nil
	}
	host, err := h.d.Roots.botHost(ctx, run.BotID)
	if err != nil {
		return nil, err
	}
	out, err := h.d.Probe.Dump(ctx, host)
	if err != nil {
		return nil, err
	}
	return memproc.PidsInPane(out, *run.PaneID, run.HerdrSession), nil
}

func (h transcriptHost) EchoTexts(ctx context.Context, turnID string) ([]string, error) {
	return poller.TurnEchoTexts(ctx, h.d.Clients.Store, turnID)
}

func (h transcriptHost) RecordRuntime(ctx context.Context, bot transcript.BotRow, row transcript.RunRow, text string) {
	run, err := h.run(ctx, row.ID)
	if err != nil {
		return
	}
	seen := transcript.ParseClaudeRuntime(text)
	var model *string
	if id := seen.Model; id != nil {
		switch cur := run.RuntimeModel; {
		case cur != nil && (strings.EqualFold(*cur, *id) || transcript.SameFamilyAlias(strings.ToLower(*cur), *id)):
		case cur != nil:
			model = id
		case bot.Model != nil && transcript.SameFamilyAlias(strings.ToLower(*bot.Model), *id):
			model = bot.Model
		default:
			model = id
		}
	}
	effort := seen.Effort
	if effort != nil && run.RuntimeEffort != nil && *run.RuntimeEffort == *effort {
		effort = nil
	}
	if model == nil && effort == nil {
		return
	}
	if bot.ManagedBy == "child" {
		if err := h.d.Child.Follow(ctx, bot.ID, model, effort); err != nil {
			slog.Warn("could not follow the claude transcript switch in the child's settings, retrying next read", "run", run.ID, "bot", bot.Name, "error", err)
			return
		}
	}
	var changed int64
	err = h.store().Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlRecordRuntime, model, effort, run.ID)
		if err != nil {
			return err
		}
		changed, err = res.RowsAffected()
		return err
	})
	if err != nil {
		slog.Warn("could not record the claude runtime from its transcript, retrying next read", "run", run.ID, "bot", bot.Name, "error", err)
		return
	}
	if changed > 0 {
		slog.Info("claude transcript: recorded the model/effort the CLI is actually running", "run", run.ID, "bot", bot.Name)
		warnOn("transcript: bot_status", h.d.Sink.BotStatusChanged(ctx, bot.ID), "bot", bot.ID)
	}
}

func (h transcriptHost) RecordStatus(ctx context.Context, bot transcript.BotRow, row transcript.RunRow, text string) {
	if at, ok := agy.LastAssistantAt(text); ok {
		err := h.store().Read(func(q db.CoreConn) error {
			return h.d.CacheClock.RecordAgyTranscript(ctx, q, bot.ID, row.ID, at)
		})
		warnOn("agy transcript: could not check the keep-warm reply; not counted as activity", err, "bot", bot.Name)
	}
	run, err := h.run(ctx, row.ID)
	if err != nil || statusline.HasStatusline(run.StatusJSON) {
		return
	}
	model := run.RuntimeModel
	if model == nil {
		model = bot.Model
	}
	var tokens *int64
	if n, ok := agy.LastInputTokens(text); ok {
		tokens = &n
	}
	json, ok := statusline.StatusJSON(model, tokens, h.d.Agy.AgyContextWindow(ctx))
	if !ok || (run.StatusJSON != nil && *run.StatusJSON == json) {
		return
	}
	err = h.store().Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlRecordStatus, json, run.ID)
		return err
	})
	if err == nil {
		warnOn("transcript: bot_status", h.d.Sink.BotStatusChanged(ctx, bot.ID), "bot", bot.ID)
	}
}
