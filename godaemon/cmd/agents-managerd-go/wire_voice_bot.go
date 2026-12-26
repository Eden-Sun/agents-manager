package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const lastRunSQL = "SELECT id, state, native_session_id FROM runs WHERE bot_id = ? ORDER BY started_at DESC, id DESC LIMIT 1"

var callEnvKeys = append([]string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", voicecall.EnvAudio}, muse.AnthropicBadEnvKeys...)

type callHost struct {
	c     *core
	conf  string
	ready func() bool
	macs  *macHosts
}

var _ voicecall.LegacyHost = (*callHost)(nil)

func (h *callHost) botEnv(bot db.Bot, host, home string) (map[string]string, bool) {
	env := map[string]string{}
	if bot.Identity != nil {
		id, ok := h.c.identityOn(host, *bot.Identity)
		if !ok || id.Kind != "claude" {
			return nil, false
		}
		for k, v := range id.Env {
			env[k] = v
		}
	}
	var own map[string]string
	if bot.EnvJSON != "" && serdejson.UnmarshalString(bot.EnvJSON, &own) != nil {
		return nil, false
	}
	for k, v := range own {
		env[k] = v
	}
	for k, v := range env {
		env[k] = config.ExpandHome(v, home)
	}
	for _, k := range callEnvKeys {
		if env[k] != "" && (k != voicecall.EnvAudio || host == tools.LocalHost) {
			return nil, false
		}
	}
	return env, true
}

func (h *callHost) supported(bot db.Bot, host string, shared bool) bool {
	if bot.Kind != "claude" || bot.ParentBotID != nil || bot.ManagedBy == "child" || shared || host != tools.LocalHost && !h.macs.isMac(host) || lcaux.RefuseDefaultSession(bot) != nil {
		return false
	}
	_, ok := h.botEnv(bot, host, os.Getenv("HOME"))
	return ok
}

func (h *callHost) launchEnv(bot db.Bot, host string) map[string]string {
	if host != tools.LocalHost || runtime.GOOS != "linux" || !voicecall.Embedded() || !h.supported(bot, host, false) {
		return nil
	}
	return map[string]string{voicecall.EnvAudio: h.conf}
}

func (s apiStateSources) VoiceCall(_ context.Context, bot db.Bot, host string, shared bool) map[string]any {
	h := s.c.callHost
	if h == nil || !h.supported(bot, host, shared) {
		return nil
	}
	if host == tools.LocalHost && !h.ready() {
		return map[string]any{"ready": false, "reason": voicecall.RefuseNoAudio}
	}
	if host != tools.LocalHost {
		if up, _ := h.macs.Known(host); !up {
			return map[string]any{"ready": false, "reason": voicecall.RefuseMacOffline}
		}
	}
	return map[string]any{"ready": true, "reason": nil}
}

func (c *core) voiceCallView(ctx context.Context, bot db.Bot, host string) (call any, known bool) {
	var shared bool
	err := c.store.Read(func(q db.CoreConn) (err error) {
		shared, err = db.IsShareBot(ctx, q, bot.ID)
		return err
	})
	if err != nil {
		return nil, false
	}
	if v := (apiStateSources{c: c}).VoiceCall(ctx, bot, host, shared); v != nil {
		return v, true
	}
	return nil, true
}

func (h *callHost) load(ctx context.Context, id string) (bot *db.Bot, project *db.Project, run *db.Run, shared bool, err error) {
	err = h.c.store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, id); err != nil || bot == nil || bot.DeletedAt != nil {
			bot = nil
			return err
		}
		if project, err = db.Fetch[db.Project](ctx, q, bot.ProjectID); err != nil {
			return err
		}
		if run, err = db.ActiveRun(ctx, q, id); err != nil {
			return err
		}
		shared, err = db.IsShareBot(ctx, q, id)
		return err
	})
	if err == nil && bot != nil && (project == nil || project.DeletedAt != nil) {
		bot = nil
	}
	return bot, project, run, shared, err
}

func (h *callHost) LegacyBot(ctx context.Context, id, runID string) (*voicecall.LegacyBot, error) {
	bot, _, run, _, err := h.load(ctx, id)
	if err != nil || bot == nil {
		return nil, err
	}
	out := &voicecall.LegacyBot{}
	if run != nil {
		out.RunID, out.RunState, out.Session = run.ID, run.State, optText(run.NativeSessionID)
		return out, nil
	}
	err = h.c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, lastRunSQL, id)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		if !rows.Next() {
			return rows.Err()
		}
		var session *string
		if err := rows.Scan(&out.LastRun, &out.LastState, &session); err != nil {
			return err
		}
		if out.LastRun == runID {
			out.Session = optText(session)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	open, err := h.c.lcRun.run.Base.Intents.Open(ctx)
	if err != nil {
		return nil, err
	}
	for _, i := range open {
		out.Settling = out.Settling || (i.Kind == "restart" && i.SubjectID == id)
	}
	return out, nil
}

func optText(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

func (h *callHost) RestartIdle(ctx context.Context, id, run, session string) (bool, error) {
	_, err := h.c.lcRun.start.RestartBotWith(ctx, id, ports.StartOpts{
		ExpectedRestartRun: &run, ResumeSession: &session, RequireIdle: true, RefuseBackgroundJobs: true, RequireEmptyComposer: true,
	})
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return false, err
	}
	switch lc.Body["reason"] {
	case "not_idle":
		return true, nil
	case "restart_run_changed":
		return false, voicecall.ErrRunChanged
	}
	return false, err
}

func (h *callHost) StartAgain(ctx context.Context, id, session string) error {
	_, err := h.c.lcRun.start.StartBotWith(ctx, id, ports.StartOpts{ResumeNative: true, ResumeRequired: true, ResumeSession: &session})
	return err
}

func (b voiceCallBots) Process(ctx context.Context, id, runID string) (voicecall.Process, error) {
	if host, err := b.c.callHost.hostOf(ctx, id); err == nil && host != tools.LocalHost {
		if up, _ := b.c.callHost.macs.Known(host); !up {
			return voicecall.Process{}, &voicecall.Refusal{Reason: voicecall.RefuseMacOffline}
		}
	}
	pane, bot, run, err := b.pane(ctx, id, runID)
	if err != nil {
		return voicecall.Process{}, err
	}
	procs, err := pane.herdr.PaneProcessInfo(ctx, pane.fence, pane.session, *run.PaneID)
	if err != nil {
		return voicecall.Process{}, err
	}
	for _, p := range procs {
		if p.PID == nil || !strings.HasPrefix(filepath.Base(strings.Fields(p.Command() + " -")[0]), "claude") {
			continue
		}
		if pane.fence.HostID != tools.LocalHost {
			return voicecall.Process{PID: int(*p.PID), Audio: true, Tools: b.c.callHost.macs.toolState(ctx, *bot, pane.fence)}, nil
		}
		raw, err := os.ReadFile("/proc/" + strconv.FormatInt(*p.PID, 10) + "/environ")
		if err != nil {
			return voicecall.Process{}, errors.New("the environment of the bot's Claude Code could not be read")
		}
		return voicecall.Process{PID: int(*p.PID), Audio: processHas(string(raw), voicecall.EnvAudio, b.c.callHost.conf)}, nil
	}
	return voicecall.Process{}, errors.New("no running Claude Code was found in the bot's pane")
}

func processHas(environ, key, want string) bool {
	for _, kv := range strings.Split(environ, "\x00") {
		if k, v, _ := strings.Cut(kv, "="); k == key {
			return v == want
		}
	}
	return false
}

func (c *core) voiceCallTools(bot db.Bot, host string) voicecall.ToolState {
	env, ok := c.callHost.botEnv(bot, host, os.Getenv("HOME"))
	if !ok || host != tools.LocalHost {
		return voicecall.ToolsUnknown
	}
	dir := env["CLAUDE_CONFIG_DIR"]
	if dir == "" {
		dir = os.Getenv("HOME")
	}
	return voicecall.ReadToolState(dir)
}

func (c *core) onCall(botID string) bool {
	id, ok := c.calls.ActiveCall()
	return ok && id == botID
}
