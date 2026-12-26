package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/identitylogin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	phoneLoadOrder   = 5
	phoneLoadStep    = "phone mode state"
	phoneCheckMax    = 15 * time.Second
	phoneProcessTry  = 250 * time.Millisecond
	phoneProcessMax  = 10 * time.Second
	phoneReadyEvery  = 3 * time.Second
	phoneModeReads   = 5
	phoneModeEvery   = 400 * time.Millisecond
	phoneCredentials = ".credentials.json"
	modeRecordedSQL  = "SELECT EXISTS(SELECT 1 FROM runs r JOIN turns t ON t.run_id=r.id WHERE r.native_session_id=? AND r.started_at>(SELECT started_at FROM runs WHERE id=?) AND t.claude_submit_event_id IS NOT NULL AND t.status IN ('completed','completed_fallback'))"
	lastRunSQL       = "SELECT id, state, native_session_id FROM runs WHERE bot_id = ? ORDER BY started_at DESC, id DESC LIMIT 1"
)

var phoneLoginEnvKeys = append([]string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", voicecall.EnvLogin, voicecall.EnvAudio}, muse.AnthropicBadEnvKeys...)

type phoneHost struct {
	c     *core
	audio *voicecall.ALSA
	env   map[string]string

	audioReady func() bool

	mu      sync.Mutex
	badFrom time.Time
	signOut bool
}

var _ voicecall.PhoneHost = (*phoneHost)(nil)

func voiceLoginDir() string { return config.ExpandHome(identitylogin.VoiceCallDir, os.Getenv("HOME")) }

func (h *phoneHost) botEnv(bot db.Bot, host string) (map[string]string, bool) {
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
		env[k] = config.ExpandHome(v, os.Getenv("HOME"))
	}
	for _, k := range phoneLoginEnvKeys {
		if env[k] != "" {
			return nil, false
		}
	}
	return env, true
}

func (h *phoneHost) supported(bot db.Bot, host string, shared bool) bool {
	if bot.Kind != "claude" || bot.ParentBotID != nil || bot.ManagedBy == "child" || host != tools.LocalHost || shared || lcaux.RefuseDefaultSession(bot) != nil {
		return false
	}
	_, ok := h.botEnv(bot, host)
	return ok
}

func (h *phoneHost) notReady() *voicecall.Refusal {
	if !h.audioReady() {
		return &voicecall.Refusal{Reason: voicecall.RefuseNoAudio}
	}
	st, err := os.Stat(filepath.Join(h.env[voicecall.EnvLogin], phoneCredentials))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return &voicecall.Refusal{Reason: voicecall.RefuseLoginUnusable, Detail: err.Error()}
		}
		return &voicecall.Refusal{Reason: voicecall.RefuseLoginMissing}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.signOut && st.ModTime().Equal(h.badFrom) {
		return &voicecall.Refusal{Reason: voicecall.RefuseLoginMissing}
	}
	return nil
}

func (h *phoneHost) noteLogin(signedOut bool) {
	st, err := os.Stat(filepath.Join(h.env[voicecall.EnvLogin], phoneCredentials))
	h.mu.Lock()
	defer h.mu.Unlock()
	h.signOut = signedOut
	if err == nil {
		h.badFrom = st.ModTime()
	}
}

func (s apiStateSources) Phone(_ context.Context, bot db.Bot, host string, shared bool) map[string]any {
	if s.c.phone == nil || !s.c.phoneHost.supported(bot, host, shared) {
		return nil
	}
	return s.c.phone.View(bot.ID, s.c.phoneHost.notReady())
}

func (h *phoneHost) load(ctx context.Context, id string) (bot *db.Bot, project *db.Project, run *db.Run, shared bool, err error) {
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

func (h *phoneHost) PhoneBot(ctx context.Context, id, runID string) (*voicecall.PhoneBot, error) {
	bot, project, run, shared, err := h.load(ctx, id)
	if err != nil || bot == nil {
		return nil, err
	}
	out := &voicecall.PhoneBot{Supported: h.supported(*bot, project.Host, shared)}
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

func (h *phoneHost) login(ctx context.Context, dir string, env map[string]string) (tools.ClaudeLogin, error) {
	ctx, cancel := context.WithTimeout(ctx, phoneCheckMax)
	defer cancel()
	fence, err := h.c.localFence(ctx)
	if err != nil {
		return tools.ClaudeLogin{}, err
	}
	bin, ok := h.c.hosts.tools.ToolPath(tools.LocalHost, "claude")
	if !ok {
		return tools.ClaudeLogin{}, errors.New("claude is not installed")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "unset CLAUDE_CONFIG_DIR %s\n", strings.Join(phoneLoginEnvKeys, " "))
	keys := make([]string, 0, len(env))
	for k := range env {
		if tools.ValidEnvName(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "export %s=%s\n", k, hosts.SHQuote(env[k]))
	}
	fmt.Fprintf(&b, "cd %s && %s %s </dev/null 2>/dev/null", hosts.SHQuote(dir), hosts.SHQuote(bin), strings.Join(tools.ClaudeLoginArgs, " "))
	res, err := h.c.rt.HostExec.Exec(ctx, fence, b.String(), nil)
	if err != nil {
		return tools.ClaudeLogin{}, err
	}
	login, ok := tools.ReadClaudeLogin(string(res.Stdout))
	if !ok {
		return tools.ClaudeLogin{}, errors.New("`claude auth status` gave no readable answer")
	}
	return login, nil
}

func sameVoiceLogin(voice, bot tools.ClaudeLogin) string {
	switch {
	case voice.Expires == 0:
		return "Claude Code did not say when the voice login expires, so it cannot be told apart from the bot's own login"
	case bot != voice:
		return "this bot's Claude Code did not take the voice login"
	}
	return ""
}

func (h *phoneHost) CheckLogin(ctx context.Context, id string) *voicecall.Refusal {
	h.noteLogin(false)
	if no := h.notReady(); no != nil {
		return no
	}
	unusable := func(why string) *voicecall.Refusal {
		return &voicecall.Refusal{Reason: voicecall.RefuseLoginUnusable, Detail: why}
	}
	bot, project, _, _, err := h.load(ctx, id)
	if err != nil || bot == nil {
		return &voicecall.Refusal{Reason: voicecall.EndRefused, Detail: "the bot could not be read"}
	}
	env, ok := h.botEnv(*bot, project.Host)
	if !ok {
		return &voicecall.Refusal{Reason: voicecall.RefuseNotSupported}
	}
	voice, err := h.login(ctx, project.Path, map[string]string{"CLAUDE_CONFIG_DIR": h.env[voicecall.EnvLogin]})
	if err != nil {
		return unusable(err.Error())
	}
	if !voice.LoggedIn {
		h.noteLogin(true)
		return &voicecall.Refusal{Reason: voicecall.RefuseLoginMissing}
	}
	if why := sameVoiceLogin(voice, voice); why != "" {
		return unusable(why)
	}
	env[voicecall.EnvLogin] = h.env[voicecall.EnvLogin]
	mine, err := h.login(ctx, project.Path, env)
	if err != nil {
		return unusable(err.Error())
	}
	if why := sameVoiceLogin(voice, mine); why != "" {
		return unusable(why)
	}
	return nil
}

func restartBusy(err error) (busy string, ok bool) {
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Body["reason"] != "not_idle" {
		return "", false
	}
	busy, _ = lc.Body["busy"].(string)
	if n, counted := lc.Body["background_jobs"].(uint32); counted && busy == "background_jobs" {
		busy = fmt.Sprintf("background_jobs:%d", n)
	}
	return busy, true
}

func phoneRefusal(err error) *voicecall.Refusal {
	busy, ok := restartBusy(err)
	if !ok {
		var lc *ports.LcError
		if errors.As(err, &lc) && lc.Body["reason"] == "cannot_resume" {
			return &voicecall.Refusal{Reason: voicecall.RefuseNoConversation}
		}
		return &voicecall.Refusal{Reason: voicecall.EndRefused, Detail: err.Error()}
	}
	if n, found := strings.CutPrefix(busy, "background_jobs:"); found {
		return &voicecall.Refusal{Reason: voicecall.RefuseBackgroundJobs, Detail: n}
	}
	switch busy {
	case "working", "turn_in_flight":
		return &voicecall.Refusal{Reason: voicecall.RefuseWorking}
	case "blocked", "composer_dialog":
		return &voicecall.Refusal{Reason: voicecall.RefuseDialog}
	case "composer_draft":
		return &voicecall.Refusal{Reason: voicecall.RefuseDraft}
	case "background_jobs_unreadable":
		return &voicecall.Refusal{Reason: voicecall.RefuseJobsUnreadable}
	case "not_running":
		return &voicecall.Refusal{Reason: voicecall.RefuseNotRunning}
	}
	return &voicecall.Refusal{Reason: voicecall.EndRefused, Detail: "the bot's state could not be confirmed: " + busy}
}

func phoneWaiting(err error) string {
	busy, ok := restartBusy(err)
	switch {
	case !ok:
		return ""
	case busy == "blocked" || busy == "composer_dialog":
		return voicecall.WaitPermission
	case busy == "composer_draft":
		return voicecall.WaitDraft
	}
	return voicecall.WaitWork
}

func (h *phoneHost) SwitchOn(ctx context.Context, id, from string, stopJobs uint32, launching func(string) error) *voicecall.Refusal {
	if err := h.audio.Prepare(); err != nil {
		return &voicecall.Refusal{Reason: voicecall.EndAudioFailed, Detail: err.Error()}
	}
	_, err := h.c.lcRun.start.RestartBotWith(ctx, id, ports.StartOpts{
		ExpectedRestartRun: &from, RequireIdle: true, RefuseBackgroundJobs: true, RequireEmptyComposer: true,
		Phone: &ports.PhoneLaunch{Env: h.env, StopJobs: stopJobs, Launching: launching},
	})
	if err != nil {
		return phoneRefusal(err)
	}
	return nil
}

func (h *phoneHost) SwitchOff(ctx context.Context, id, run, session string, force bool) (string, error) {
	_, err := h.c.lcRun.start.RestartBotWith(ctx, id, ports.StartOpts{
		ExpectedRestartRun: &run, ResumeSession: &session, PhoneReturn: true,
		RequireIdle: !force, RefuseBackgroundJobs: !force, RequireEmptyComposer: !force,
	})
	if waiting := phoneWaiting(err); waiting != "" {
		return waiting, nil
	}
	var lc *ports.LcError
	if errors.As(err, &lc) && lc.Body["reason"] == "restart_run_changed" {
		return "", voicecall.ErrRunChanged
	}
	return "", err
}

func (h *phoneHost) StartNormal(ctx context.Context, id, session string) error {
	_, err := h.c.lcRun.start.StartBotWith(ctx, id, ports.StartOpts{ResumeNative: true, ResumeRequired: true, ResumeSession: &session, PhoneReturn: true})
	return err
}

func (h *phoneHost) OnVoiceLogin(ctx context.Context, id, runID string) error {
	var last error
	for end := time.Now().Add(phoneProcessMax); ; {
		if last = h.onVoiceLogin(ctx, id, runID); last == nil || time.Now().After(end) {
			return last
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(phoneProcessTry):
		}
	}
}

func (h *phoneHost) onVoiceLogin(ctx context.Context, id, runID string) error {
	pane, _, run, err := voiceCallBots{h.c}.pane(ctx, id, runID)
	if err != nil {
		return err
	}
	procs, err := pane.herdr.PaneProcessInfo(ctx, pane.fence, pane.session, *run.PaneID)
	if err != nil {
		return err
	}
	for _, p := range procs {
		if p.PID == nil || !strings.HasPrefix(filepath.Base(strings.Fields(p.Command() + " -")[0]), "claude") {
			continue
		}
		raw, err := os.ReadFile("/proc/" + strconv.FormatInt(*p.PID, 10) + "/environ")
		if err != nil {
			return errors.New("the environment of the bot's Claude Code could not be checked")
		}
		if !processHas(string(raw), h.env) {
			return errors.New("the bot's Claude Code did not start with the voice login")
		}
		return nil
	}
	return errors.New("no running Claude Code was found in the bot's pane")
}

func processHas(environ string, want map[string]string) bool {
	found := 0
	for _, kv := range strings.Split(environ, "\x00") {
		k, v, _ := strings.Cut(kv, "=")
		if w, ok := want[k]; ok && v == w {
			found++
		}
	}
	return found == len(want)
}

func (h *phoneHost) Hold(id string, held, canStart bool) { h.c.holds.SetPhone(id, held, canStart) }

func (h *phoneHost) ModeRecorded(ctx context.Context, session, phoneRun string) (recorded bool, err error) {
	err = h.c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, modeRecordedSQL, session, phoneRun)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		if rows.Next() {
			if err := rows.Scan(&recorded); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return recorded, err
}

func (h *phoneHost) OwnMode(ctx context.Context, id, run string) (string, *voicecall.Refusal) {
	no := &voicecall.Refusal{Reason: voicecall.RefuseModeUnreadable}
	for range phoneModeReads {
		if screen, err := (voiceCallBots{h.c}).Screen(ctx, id, run); err == nil {
			if mode, ok := voicecall.OwnMode(screen); ok {
				return mode, nil
			}
			if delivery.ClaudeOpenChoiceMenu(screen) {
				return "", &voicecall.Refusal{Reason: voicecall.RefuseDialog}
			}
		}
		select {
		case <-ctx.Done():
			return "", no
		case <-time.After(phoneModeEvery):
		}
	}
	return "", no
}

func (h *phoneHost) Flush(id string) { h.c.lcSend.send.Queue.ScheduleFlushQueued(id) }

func (h *phoneHost) Stopped(id string) {
	h.c.lcSend.send.Queue.RevokeOrphanedQueuedTurns(context.Background(), id, "bot 已被停止")
}

func (h *phoneHost) Changed(id string) { h.c.apiEmit("bot_changed", map[string]any{"bot_id": id}) }

func (h *phoneHost) watchReady(ctx context.Context) {
	last := ""
	for first := true; ; first = false {
		now := ""
		if no := h.notReady(); no != nil {
			now = no.Reason
		}
		if !first && now != last {
			h.allChanged(ctx)
		}
		last = now
		select {
		case <-ctx.Done():
			return
		case <-time.After(phoneReadyEvery):
		}
	}
}

func (h *phoneHost) allChanged(ctx context.Context) {
	var bots []db.Bot
	if err := h.c.store.Read(func(q db.CoreConn) (err error) {
		bots, err = db.LiveBots(ctx, q)
		return err
	}); err != nil {
		slog.Warn("phone mode: the bots could not be listed", "error", err)
		return
	}
	for _, b := range bots {
		if b.Kind == "claude" && b.ParentBotID == nil {
			h.Changed(b.ID)
		}
	}
}

func (c *core) voiceCallTools(bot db.Bot, host string) voicecall.ToolState {
	env, ok := c.phoneHost.botEnv(bot, host)
	if !ok {
		return voicecall.ToolsUnknown
	}
	dir := env["CLAUDE_CONFIG_DIR"]
	if dir == "" {
		dir = os.Getenv("HOME")
	}
	return voicecall.ReadToolState(dir)
}
