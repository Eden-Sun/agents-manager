package herdrupgrade

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrrecovery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const (
	LogFile = "herdr-update.log"

	EventProgress = "herdr_update_progress"
	EventDone     = "herdr_update_done"

	upstreamKind = "herdr"
	taskName     = "herdr update"

	sqlRunningCLIUpdate = "SELECT id, kind FROM cli_updates WHERE host = ? AND status = 'running'"
)

type Deps struct {
	Store          *db.CoreStore
	Registry       *Registry
	Windows        MaintenanceWindows
	Hosts          Hosts
	Upstream       Upstream
	OpsFor         func(ctx context.Context, host string) (Ops, bool)
	Bots           Bots
	Ping           Pinger
	RefreshVersion func(ctx context.Context, host string)
	Emit           func(ctx context.Context, kind string, payload any) error
	Tasks          ports.BgTasks
	Clock          ports.Clock
	DataDir        string
	Timing         Timing
}

type Service struct {
	d Deps
}

func New(d Deps) (*Service, error) {
	for _, dep := range []struct {
		name    string
		missing bool
	}{
		{"Store", d.Store == nil},
		{"Registry", d.Registry == nil},
		{"Windows", d.Windows == nil},
		{"Hosts", d.Hosts == nil},
		{"Upstream", d.Upstream == nil},
		{"OpsFor", d.OpsFor == nil},
		{"Bots", d.Bots == nil},
		{"Ping", d.Ping == nil},
		{"RefreshVersion", d.RefreshVersion == nil},
		{"Emit", d.Emit == nil},
		{"Tasks", d.Tasks == nil},
		{"Clock", d.Clock == nil},
		{"DataDir", d.DataDir == ""},
	} {
		if dep.missing {
			return nil, errors.New("herdrupgrade: " + dep.name + " is required")
		}
	}
	if d.Timing == (Timing{}) {
		d.Timing = DefaultTiming()
	}
	return &Service{d: d}, nil
}

type update struct {
	id      string
	host    string
	session string
	target  string
	state   *updateState
}

type updateState struct {
	window  *Window
	swapped []swapped
}

func (s *Service) sessionForResponse(host string) string {
	if session, ok := s.d.Hosts.SessionForHost(host); ok {
		return session
	}
	session, _ := s.d.Hosts.SessionForHost(hosts.LocalHost)
	return session
}

func (s *Service) affected(ctx context.Context, host string) (herdrrecovery.Affected, error) {
	var plan herdrrecovery.Affected
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		plan, err = herdrrecovery.AffectedOn(ctx, q, host)
		return err
	})
	return plan, err
}

func (s *Service) runningCLIUpdate(ctx context.Context, host string) (id, kind string, found bool, err error) {
	err = s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlRunningCLIUpdate, host)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		if !rows.Next() {
			return rows.Err()
		}
		found = true
		return rows.Scan(&id, &kind)
	})
	return id, kind, found, err
}

func (s *Service) Start(ctx context.Context, host string, targetVersion *string) (map[string]any, error) {
	current, behind := s.d.Upstream.BehindTargetForHost(upstreamKind, host)
	ops, ok := s.d.OpsFor(ctx, host)
	if !ok {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "host"}
	}
	target := ""
	if targetVersion != nil {
		target, _ = triageledger.VersionString(strings.TrimSpace(*targetVersion))
	}
	if target == "" {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: "要帶 target_version（確認框寫的那一版，例如 0.9.3）"}
	}
	if s.d.Hosts.IsSharedHost(ctx, host) {
		return nil, ports.NewLcConflict("shared_session", map[string]any{
			"host":                   host,
			"manual_upgrade_command": manualUpgradeCommand,
			"message":                host + " 的 herdr session 也是別顆 daemon 在用的；確認沒有別的 daemon 後，到主機設定關閉共用 session 再試",
		})
	}
	if !behind || !sameVersion(current, target) {
		message := host + " 的 herdr 已經沒有等著升級的新版（可能剛升好了），這一下沒有動作"
		var currentTarget any
		if behind {
			currentTarget = current
			message = fmt.Sprintf("%s 的 herdr 現在要升的是 %s，不是確認框寫的 %s；重新開確認框再按一次", host, current, target)
		}
		return nil, ports.NewLcConflict("stale_target", map[string]any{
			"host": host, "target_version": target, "current_target": currentTarget, "message": message,
		})
	}
	plan, err := s.affected(ctx, host)
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: "讀不到 bot 狀態，沒有開始：" + err.Error()}
	}
	u := update{id: db.NewULID(), host: host, session: s.sessionForResponse(host), target: target, state: &updateState{}}
	holder, claimed := s.d.Registry.claim(Progress{
		UpdateID:             u.id,
		Host:                 host,
		TargetVersion:        target,
		Phase:                phaseDownloading,
		StartedAt:            db.Now(),
		Session:              u.session,
		ManualUpgradeCommand: manualUpgradeCommand,
	})
	if !claimed {
		return nil, ports.NewLcConflict("herdr_update_in_progress", map[string]any{
			"update_id": holder.UpdateID, "host": holder.Host,
			"message": fmt.Sprintf("herdr 已經在更新（%s），這一下沒有再開一次", holder.Phase),
		})
	}
	id, kind, found, err := s.runningCLIUpdate(ctx, host)
	if err != nil {
		s.d.Registry.release(u.id)
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: "讀不到 CLI 安裝紀錄，沒有開始：" + err.Error()}
	}
	if found {
		s.d.Registry.release(u.id)
		return nil, ports.NewLcConflict("cli_update_in_progress", map[string]any{
			"update_id": id, "host": host, "kind": kind,
			"message": fmt.Sprintf("%s 正在安裝 %s（安裝完會重啟 bot），先等它結束再更新 herdr", host, kind),
		})
	}
	s.d.Tasks.Go(context.WithoutCancel(ctx), taskName, func(ctx context.Context) {
		defer s.d.Registry.release(u.id)
		done := func() (result map[string]any) {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("herdr update panicked", "update", u.id, "panic", r)
					result = s.panicResult(context.WithoutCancel(ctx), u, r)
				}
			}()
			return s.run(ctx, ops, u)
		}()
		s.d.Registry.release(u.id)
		s.emit(ctx, EventDone, done)
	})
	resume := make([]any, 0, len(plan.Resume))
	for _, b := range plan.Resume {
		resume = append(resume, map[string]any{"bot_id": b.BotID, "name": b.Name})
	}
	return map[string]any{
		"update_id":              u.id,
		"host":                   host,
		"target_version":         target,
		"started":                true,
		"phase":                  phaseDownloading,
		"session":                u.session,
		"manual_upgrade_command": manualUpgradeCommand,
		"will_resume":            resume,
		"children_lost":          childrenJSON(plan.Children),
	}, nil
}

func (s *Service) panicResult(ctx context.Context, u update, r any) map[string]any {
	detail := fmt.Sprintf("更新途中發生未預期錯誤（%v）", r)
	if u.state != nil {
		if len(u.state.swapped) > 0 {
			detail += fmt.Sprintf("；已換的檔案沒有自動換回，備份在 %s", backups(u.state.swapped))
		}
		if u.state.window != nil {
			if _, err := s.closeWindow(ctx, *u.state.window, "更新發生未預期錯誤，關閉維護窗口"); err != nil {
				slog.Warn("herdr update: closing the maintenance window after a panic failed", "update", u.id, "error", err)
			}
			u.state.window = nil
		}
	}
	var failedPhase *string
	if list := s.d.Registry.RunningList(); len(list) > 0 {
		phase := list[0].Phase
		failedPhase = &phase
	}
	return map[string]any{
		"update_id": u.id, "host": u.host, "ok": false, "from": optional(nil), "to": u.target,
		"resumed": []any{}, "failed": []any{}, "children_lost": []any{},
		"phase": "done", "failed_phase": optional(failedPhase), "session": u.session,
		"manual_upgrade_command": manualUpgradeCommand, "binaries": []any{},
		"reason": "panicked", "detail": detail,
	}
}

func childrenJSON(kids []herdrrecovery.LostChild) []any {
	out := make([]any, 0, len(kids))
	for _, k := range kids {
		out = append(out, map[string]any{"bot_id": k.BotID, "name": k.Name, "parent_bot_id": optional(k.ParentBotID)})
	}
	return out
}

func (s *Service) emit(ctx context.Context, kind string, payload any) {
	if err := s.d.Emit(context.WithoutCancel(ctx), kind, payload); err != nil {
		slog.Warn("herdr update event not emitted", "kind", kind, "error", err)
	}
}

func (s *Service) logLine(u update, phase, msg string) {
	slog.Info("herdr update: "+msg, "update", u.id, "phase", phase)
	line := fmt.Sprintf("%s %s %s %s %s\n", db.Now(), u.id, u.target, phase, strings.ReplaceAll(msg, "\n", " "))
	file := filepath.Join(s.d.DataDir, LogFile)
	f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o666)
	if err == nil {
		_, err = f.WriteString(line)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		slog.Warn("cannot append to herdr-update.log", "path", file, "error", err)
	}
}

func (s *Service) phase(ctx context.Context, u update, phase, msg string) {
	s.d.Registry.setPhase(u.id, phase)
	s.logLine(u, phase, msg)
	s.emit(ctx, EventProgress, map[string]any{
		"update_id": u.id, "host": u.host, "target_version": u.target, "phase": phase,
		"session": u.session, "manual_upgrade_command": manualUpgradeCommand,
	})
}

func (s *Service) waitServer(ctx context.Context, host, expected string) (string, error) {
	deadline := s.d.Clock.MonoNow() + ports.MonoTime(s.d.Timing.RestartMax)
	for {
		v, protocol, err := s.pingVersion(ctx, host)
		last := ""
		switch {
		case err != nil:
			last = err.Error()
		case !sameVersion(v, expected):
			last = fmt.Sprintf("server 回報 %s，不是 %s", v, expected)
		case herdr.ProtocolSupported(protocol):
			return v, nil
		default:
			last = fmt.Sprintf("server 是 %s，但 protocol %d 不是這顆 daemon 認得的（%s）", v, protocol, supportedProtocols())
		}
		if s.d.Clock.MonoNow() >= deadline {
			return "", fmt.Errorf("%s 內沒等到 %s：%s", debugDuration(s.d.Timing.RestartMax), expected, last)
		}
		if err := s.d.Clock.Sleep(ctx, s.d.Timing.RestartPoll); err != nil {
			return "", err
		}
	}
}

func (s *Service) waitServerAny(ctx context.Context, host string) (string, error) {
	deadline := s.d.Clock.MonoNow() + ports.MonoTime(s.d.Timing.RestartMax)
	for {
		v, _, err := s.pingVersion(ctx, host)
		if err == nil {
			return v, nil
		}
		if s.d.Clock.MonoNow() >= deadline {
			return "", err
		}
		if err := s.d.Clock.Sleep(ctx, s.d.Timing.RestartPoll); err != nil {
			return "", err
		}
	}
}

func (s *Service) pingVersion(ctx context.Context, host string) (string, uint32, error) {
	pong, err := s.d.Ping.PingHost(ctx, host)
	if err != nil {
		return "", 0, err
	}
	if v, ok := herdr.CLIVersionString(pong.Version); ok {
		return v, pong.Protocol, nil
	}
	if v, ok := triageledger.VersionString(pong.Version); ok {
		return v, pong.Protocol, nil
	}
	return pong.Version, pong.Protocol, nil
}
