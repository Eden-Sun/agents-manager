package claudesessionwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	Sweep          = 300 * time.Second
	FirstSweep     = 90 * time.Second
	NoSessionAfter = 180 * time.Second
	RetryAfter     = 3600 * time.Second
	ExecTimeout    = 40 * time.Second
	HookMark       = "herdr-agent-state"
)

type HookState int

const (
	HookMissing HookState = iota
	HookPresent
)

func SettingsHookState(settings *string) HookState {
	if settings == nil {
		return HookMissing
	}
	var doc any
	if err := json.Unmarshal([]byte(*settings), &doc); err != nil {
		return HookMissing
	}
	root, _ := doc.(map[string]any)
	hooks, _ := root["hooks"].(map[string]any)
	entries, _ := hooks["SessionStart"].([]any)
	for _, e := range entries {
		entry, _ := e.(map[string]any)
		inner, _ := entry["hooks"].([]any)
		for _, h := range inner {
			hook, _ := h.(map[string]any)
			if command, ok := hook["command"].(string); ok && strings.Contains(command, HookMark) {
				return HookPresent
			}
		}
	}
	return HookMissing
}

type ConfigDir struct {
	Identities []string
	Dir        string
}

func (c ConfigDir) Label() string {
	names := make([]string, len(c.Identities))
	for i, id := range c.Identities {
		names[i] = id
		if id == "" {
			names[i] = "預設"
		}
	}
	return fmt.Sprintf("%s（%s）", strings.Join(names, "／"), c.Dir)
}

func (c ConfigDir) InstallCommand() string {
	return fmt.Sprintf("CLAUDE_CONFIG_DIR=%s herdr integration install claude", herdr.ShQuote(c.Dir))
}

func (c ConfigDir) has(identity string) bool {
	for _, id := range c.Identities {
		if id == identity {
			return true
		}
	}
	return false
}

type Probe interface {
	ConfigDirs(ctx context.Context, host string) []ConfigDir
	ReadSettings(ctx context.Context, host, dir string) (*string, error)
	Install(ctx context.Context, host, dir string) error
}

type OutcomeKind int

const (
	Present OutcomeKind = iota
	Installed
	Failed
)

type Outcome struct {
	Kind OutcomeKind
	Why  string
}

func EnsureDir(ctx context.Context, probe Probe, host string, cd ConfigDir) (Outcome, bool) {
	text, err := probe.ReadSettings(ctx, host, cd.Dir)
	if err != nil {
		slog.Debug("could not read the claude settings.json to check the herdr hook", "host", host, "dir", cd.Dir, "error", err)
		return Outcome{}, false
	}
	if SettingsHookState(text) == HookPresent {
		return Outcome{Kind: Present}, true
	}
	if err := probe.Install(ctx, host, cd.Dir); err != nil {
		return Outcome{Kind: Failed, Why: err.Error()}, true
	}
	text, err = probe.ReadSettings(ctx, host, cd.Dir)
	if err != nil {
		return Outcome{Kind: Failed, Why: fmt.Sprintf("裝完重讀 settings.json 失敗：%s", err)}, true
	}
	if SettingsHookState(text) == HookPresent {
		return Outcome{Kind: Installed}, true
	}
	return Outcome{Kind: Failed, Why: "herdr integration install 回報成功，但 settings.json 仍沒有 SessionStart hook"}, true
}

type attemptKey struct{ host, dir string }

type attempt struct {
	at  time.Time
	why string
}

type Attempts struct {
	mu  sync.Mutex
	m   map[attemptKey]attempt
	Now func() time.Time
}

func (a *Attempts) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Attempts) recentFailure(host, dir string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	got, ok := a.m[attemptKey{host, dir}]
	if !ok || a.now().Sub(got.at) >= RetryAfter {
		return "", false
	}
	return got.why, true
}

func (a *Attempts) note(host, dir string, outcome Outcome) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := attemptKey{host, dir}
	if outcome.Kind == Failed {
		if a.m == nil {
			a.m = map[attemptKey]attempt{}
		}
		a.m[key] = attempt{at: a.now(), why: outcome.Why}
		return
	}
	delete(a.m, key)
}

type Handled struct {
	Host    string
	Dir     ConfigDir
	Outcome Outcome
}

func EnsureHost(ctx context.Context, probe Probe, attempts *Attempts, host string) []Handled {
	var out []Handled
	for _, cd := range probe.ConfigDirs(ctx, host) {
		var outcome Outcome
		if why, ok := attempts.recentFailure(host, cd.Dir); ok {
			outcome = Outcome{Kind: Failed, Why: why}
		} else if got, ok := EnsureDir(ctx, probe, host, cd); ok {
			outcome = got
		} else {
			continue
		}
		attempts.note(host, cd.Dir, outcome)
		if outcome.Kind != Present {
			out = append(out, Handled{Host: host, Dir: cd, Outcome: outcome})
		}
	}
	return out
}

type StuckRun struct {
	RunID    string
	BotID    string
	BotName  string
	Identity string
	Host     string
}

const sqlStuckRuns = "SELECT r.id AS run_id, r.bot_id AS bot_id, b.name AS bot_name, COALESCE(NULLIF(r.runtime_identity, ''), b.identity, '') AS identity, p.host AS host " +
	"FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id " +
	"WHERE r.state = 'running' AND b.kind IN ('claude','muse-claude') AND r.adopted = 1 AND b.inject_hooks = 0 AND b.deleted_at IS NULL " +
	"AND (r.native_session_id IS NULL OR r.native_session_id = '') AND r.started_at < ?"

func StuckRuns(ctx context.Context, s *db.CoreStore, startedBefore string) ([]StuckRun, error) {
	var out []StuckRun
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlStuckRuns, startedBefore)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r StuckRun
			if err := rows.Scan(db.StrictDests(&r.RunID, &r.BotID, &r.BotName, &r.Identity, &r.Host)...); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func alert(ctx context.Context, s *db.CoreStore, key string, botID *string, payload map[string]any) {
	if _, _, err := supervisorinbox.PushOpsAlert(ctx, s, key, botID, payload); err != nil {
		slog.Warn("could not queue the claude session ops_alert", "key", key, "error", err)
	}
}

func ReportHandled(ctx context.Context, s *db.CoreStore, handled []Handled) {
	for _, h := range handled {
		if h.Outcome.Kind == Installed {
			slog.Info("installed the herdr claude hook into this identity's config dir (settings.json backed up once as settings.json.am-bak-herdr)", "host", h.Host, "dir", h.Dir.Dir)
			continue
		}
		if h.Outcome.Kind != Failed {
			continue
		}
		why := h.Outcome.Why
		slog.Warn("could not install the herdr claude hook: child agents on this identity get no session and fall back to screen scraping", "host", h.Host, "dir", h.Dir.Dir, "error", why)
		key := fmt.Sprintf("ops_alert:daemon:claude_identity_hook_install_failed:%s:%s", h.Host, h.Dir.Dir)
		alert(ctx, s, key, nil, map[string]any{
			"source":  "daemon",
			"reason":  "claude_identity_hook_install_failed",
			"subject": fmt.Sprintf("%s:%s", h.Host, h.Dir.Dir),
			"detail":  fmt.Sprintf("%s 的 claude config 目錄 %s 缺 herdr 的 SessionStart hook（%s），daemon 自動補裝失敗：%s。用這個身分開的 claude 子 agent 綁不到 session、回合只能靠畫面快照（completed_fallback）。", h.Host, h.Dir.Label(), HookMark, why),
			"action":  fmt.Sprintf("在 %s 上手動跑 `%s`，確認 settings.json 的 hooks.SessionStart 有 %s。daemon 約 1 小時後會再試一次。", h.Host, h.Dir.InstallCommand(), HookMark),
		})
	}
}

func ReportStuck(ctx context.Context, s *db.CoreStore, stuck []StuckRun, handled []Handled) {
	for _, r := range stuck {
		cause := "身分目錄的 herdr hook 在；查 `herdr agent get` 的 agent_session、`herdr integration status` 是不是過期"
		for _, h := range handled {
			if h.Host != r.Host || !h.Dir.has(r.Identity) {
				continue
			}
			if h.Outcome.Kind == Failed {
				cause = fmt.Sprintf("原因：身分目錄 %s 缺 herdr 的 SessionStart hook（%s），自動補裝失敗：%s。手動補裝：`%s`", h.Dir.Label(), HookMark, h.Outcome.Why, h.Dir.InstallCommand())
			} else {
				cause = fmt.Sprintf("身分目錄 %s 缺 hook，daemon 剛補裝好；這顆要重開才會綁上 session", h.Dir.Label())
			}
			break
		}
		slog.Warn("claude child has been running without a session: transcript is not readable, turns will complete as completed_fallback", "run", r.RunID, "bot", r.BotName, "host", r.Host, "identity", r.Identity)
		identity := r.Identity
		if identity == "" {
			identity = "預設"
		}
		bot := r.BotID
		alert(ctx, s, "ops_alert:daemon:claude_child_no_session:"+r.RunID, &bot, map[string]any{
			"source":   "daemon",
			"reason":   "claude_child_no_session",
			"subject":  r.BotName,
			"bot_id":   r.BotID,
			"bot_name": r.BotName,
			"run_id":   r.RunID,
			"detail":   fmt.Sprintf("claude 子 agent `%s`（%s，身分 %s）已經在跑超過 %d 秒，還是沒有 session 登記：讀不到對話檔，每個回合都只能靠畫面快照。%s", r.BotName, r.Host, identity, int(NoSessionAfter/time.Second), cause),
			"action":   "hook 到位後這顆 agent 要重開（/exit 後 `herdr agent start … -- --resume <session>`）才會綁上 session。",
		})
	}
}

type Host struct {
	Name      string
	Connected bool
}

func SweepOnce(ctx context.Context, s *db.CoreStore, probe Probe, attempts *Attempts, hosts []Host, startedBefore string) {
	var handled []Handled
	for _, h := range hosts {
		if h.Connected {
			handled = append(handled, EnsureHost(ctx, probe, attempts, h.Name)...)
		}
	}
	ReportHandled(ctx, s, handled)
	stuck, err := StuckRuns(ctx, s, startedBefore)
	if err != nil {
		slog.Warn("could not list claude runs without a session", "error", err)
		return
	}
	ReportStuck(ctx, s, stuck, handled)
}

func Preflight(ctx context.Context, probe Probe, host string, identity *string) (string, bool) {
	want := ""
	if identity != nil {
		want = strings.TrimSpace(*identity)
	}
	for _, cd := range probe.ConfigDirs(ctx, host) {
		if !cd.has(want) {
			continue
		}
		outcome, ok := EnsureDir(ctx, probe, host, cd)
		if !ok || outcome.Kind != Failed {
			return "", false
		}
		return fmt.Sprintf("身分目錄 %s 缺 herdr 的 SessionStart hook（%s），啟動前自動補裝失敗：%s。這顆 claude 不會有 session（讀不到對話檔、回合只能靠畫面快照）。手動補裝：`%s`",
			cd.Label(), HookMark, outcome.Why, cd.InstallCommand()), true
	}
	return "", false
}
