package toolinstall

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/identitylogin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	Deadline      = 15 * time.Minute
	Startup       = 12 * time.Second
	poll          = time.Second
	paneGoneAfter = 3
	EventDone     = "tool_install_done"
)

var ErrNotReady = errors.New("toolinstall: dependencies are not wired")

type Herdr interface {
	PaneShell(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (ports.HerdrPaneShell, error)
}

type Prompter interface {
	Prompt(ctx context.Context, bot, text, crid string) (ports.PromptOut, error)
}

type Deps struct {
	Hosts        identitylogin.Fences
	Shells       identitylogin.Shells
	Herdr        Herdr
	Detect       func(ctx context.Context, host string, fence ports.HostFence) (tools.HostTools, error)
	HostChanged  func(ctx context.Context, fence ports.HostFence)
	Emit         func(ctx context.Context, kind string, payload map[string]any)
	Store        *db.CoreStore
	Prompts      Prompter
	Lifetime     context.Context
	Now          func() time.Time
	Sleep        func(ctx context.Context, d time.Duration) bool
	KindDisabled func(ctx context.Context, host, kind string) bool
}

type slot struct{ host, kind string }

type Service struct {
	d Deps

	mu      sync.Mutex
	running map[slot]bool
}

func New(d Deps) (*Service, error) {
	if d.Hosts == nil || d.Shells == nil || d.Herdr == nil || d.Detect == nil || d.HostChanged == nil || d.Emit == nil ||
		d.Store == nil || d.Prompts == nil || d.Lifetime == nil {
		return nil, ErrNotReady
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Sleep == nil {
		d.Sleep = identitylogin.SleepFor
	}
	return &Service{d: d, running: map[slot]bool{}}, nil
}

func (s *Service) take(k slot) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[k] {
		return false
	}
	s.running[k] = true
	return true
}

func (s *Service) release(k slot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.running, k)
}

func isShellName(p ports.HerdrProcessInfo) bool {
	var name string
	switch {
	case len(p.Argv) > 0:
		name = p.Argv[0]
	case p.Argv0 != nil:
		name = *p.Argv0
	default:
		return false
	}
	switch strings.TrimLeft(filepath.Base(name), "-") {
	case "sh", "bash", "zsh", "fish", "dash", "ksh":
		return true
	}
	return false
}

func InstallerBusy(shell ports.HerdrPaneShell) bool {
	return slices.ContainsFunc(shell.ForegroundProcesses, func(p ports.HerdrProcessInfo) bool {
		if shell.ShellPID != nil && p.PID != nil {
			return *p.PID != *shell.ShellPID
		}
		return !isShellName(p)
	})
}

func validInstallID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func (s *Service) Start(ctx context.Context, host, kind string, requestedID *string) (map[string]any, error) {
	var installID string
	switch {
	case requestedID == nil:
		installID = db.NewULID()
	case validInstallID(*requestedID):
		installID = *requestedID
	default:
		return nil, identitylogin.Bad("invalid install_id")
	}
	if s.d.KindDisabled != nil && s.d.KindDisabled(ctx, host, kind) {
		return nil, ports.NewLcConflict("kind_disabled", map[string]any{"host": host, "kind": kind, "message": "主機 " + host + " 的 " + kind + " 已停用（kind_prefs），略過安裝"})
	}
	command, ok := tools.InstallShellCommand(kind)
	if !ok {
		if kind == "agy" {
			return nil, identitylogin.Bad("agy 不走 tools/install，請用 POST /api/hosts/{name}/agy/install")
		}
		return nil, identitylogin.Bad("kind must be claude, codex or grok")
	}
	fence, err := identitylogin.HostFence(ctx, s.d.Hosts, host)
	if err != nil {
		return nil, err
	}
	k := slot{host, kind}
	if !s.take(k) {
		return nil, ports.NewLcConflict("tool_install_in_progress", map[string]any{"host": host, "kind": kind})
	}
	watching := false
	defer func() {
		if !watching {
			s.release(k)
		}
	}()
	shell, err := identitylogin.OpenAndRun(ctx, s.d.Hosts, s.d.Shells, fence, host, command, "the install", nil)
	if err != nil {
		return nil, err
	}
	watching = true
	go func() {
		defer gosafe.Recover("toolinstall.Service.Start")
		defer s.release(k)
		s.watch(install{host: host, kind: kind, pane: shell.PaneID, session: ports.SessionID(shell.HerdrSession), id: installID, fence: fence})
	}()
	return map[string]any{"pane_id": shell.PaneID, "mode": "shell", "install_id": installID}, nil
}

type Observed int

const (
	Busy Observed = iota
	Idle
	Unreadable
)

type End int

const (
	Running End = iota
	Finished
	PaneGone
	Timeout
)

type Tracker struct {
	sawBusy    bool
	unreadable int
}

func (t *Tracker) Step(seen Observed, elapsed time.Duration) End {
	if elapsed >= Deadline {
		return Timeout
	}
	switch seen {
	case Unreadable:
		t.unreadable++
		if t.unreadable >= paneGoneAfter {
			return PaneGone
		}
	case Busy:
		t.unreadable = 0
		t.sawBusy = true
	case Idle:
		t.unreadable = 0
		if t.sawBusy || elapsed >= Startup {
			return Finished
		}
	}
	return Running
}

type install struct {
	host    string
	kind    string
	pane    string
	session ports.SessionID
	id      string
	fence   ports.HostFence
}

func completion(in install, end End, detected, superseded bool) map[string]any {
	installed := !superseded && end == Finished && detected
	outcome, pane := "failed", in.pane
	switch {
	case superseded:
		outcome, pane = "superseded", ""
	case end == Timeout:
		outcome = "timeout"
	case installed:
		outcome = "installed"
	}
	return map[string]any{
		"host": in.host, "kind": in.kind, "install_id": in.id,
		"outcome": outcome, "installed": installed, "pane_id": pane,
		"pane_kept": !superseded && end != PaneGone && !installed,
		"timed_out": end == Timeout,
	}
}

func (s *Service) observe(ctx context.Context, in install) Observed {
	shell, err := s.d.Herdr.PaneShell(ctx, in.fence, in.session, in.pane)
	switch {
	case err != nil:
		return Unreadable
	case InstallerBusy(shell):
		return Busy
	}
	return Idle
}

func (s *Service) watch(in install) {
	ctx := s.d.Lifetime
	started := s.d.Now()
	var tracker Tracker
	end := Running
	for end == Running {
		if !s.d.Sleep(ctx, poll) {
			return
		}
		current, err := s.d.Hosts.IsCurrent(ctx, in.fence)
		if err != nil {
			return
		}
		if !current {
			s.d.Emit(ctx, EventDone, completion(in, PaneGone, false, true))
			return
		}
		seen := s.observe(ctx, in)
		end = tracker.Step(seen, s.d.Now().Sub(started))
	}
	detected, err := s.d.Detect(ctx, in.host, in.fence)
	if errors.Is(err, tools.ErrSuperseded) {
		s.d.Emit(ctx, EventDone, completion(in, end, false, true))
		return
	}
	if err != nil {
		slog.Warn("re-detect after tool install failed", "host", in.host, "error", err)
	} else {
		s.d.HostChanged(ctx, in.fence)
	}
	s.finish(ctx, in, end, err == nil && detected.Tools[in.kind].Installed)
}

func (s *Service) finish(ctx context.Context, in install, end End, detected bool) {
	done := completion(in, end, detected, false)
	ran, _ := s.d.Hosts.RunIfCurrent(ctx, in.fence, func(ctx context.Context) error {
		if done["installed"] == true {
			_ = s.d.Shells.Close(ctx, in.host, in.pane)
		}
		s.d.Emit(ctx, EventDone, done)
		return nil
	})
	if !ran {
		s.d.Emit(ctx, EventDone, completion(in, end, false, true))
	}
}

func kindsList() string {
	last := len(config.CLIKinds) - 1
	return strings.Join(config.CLIKinds[:last], ", ") + " or " + config.CLIKinds[last]
}

func (s *Service) ViaBot(ctx context.Context, host, kind, viaBotID string) (ports.PromptOut, error) {
	if !slices.Contains(config.CLIKinds, kind) {
		return ports.PromptOut{}, identitylogin.Bad("kind must be " + kindsList())
	}
	if _, err := identitylogin.HostFence(ctx, s.d.Hosts, host); err != nil {
		return ports.PromptOut{}, err
	}
	var bot *db.Bot
	var project *db.Project
	if err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		if bot, err = db.Fetch[db.Bot](ctx, q, viaBotID); err != nil || bot == nil || bot.DeletedAt != nil {
			return err
		}
		project, err = db.ProjectByID(ctx, q, bot.ProjectID)
		return err
	}); err != nil {
		return ports.PromptOut{}, identitylogin.Upstream(err)
	}
	if bot == nil || bot.DeletedAt != nil {
		return ports.PromptOut{}, identitylogin.NotFound("bot")
	}
	if project == nil || project.DeletedAt != nil {
		return ports.PromptOut{}, identitylogin.NotFound("project")
	}
	if project.Host != host {
		return ports.PromptOut{}, identitylogin.Bad(fmt.Sprintf("bot `%s` lives on host `%s`, not `%s`", bot.Name, project.Host, host))
	}
	text, ok := tools.InstallPrompt(kind)
	if !ok {
		return ports.PromptOut{}, identitylogin.Bad("unknown kind")
	}
	return s.d.Prompts.Prompt(ctx, bot.ID, text, fmt.Sprintf("tools-install:%s:%s", kind, db.NewULID()))
}
