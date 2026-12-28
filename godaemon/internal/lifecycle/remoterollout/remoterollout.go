package remoterollout

import (
	"context"
	_ "embed"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

//go:embed codex_async_question_tail.py
var tailScript string

const (
	TailBytes          uint64 = 8 * 1024 * 1024
	ContextReadTimeout        = 5 * time.Second
	defaultCodexHome          = "~/.codex"
	OutputLimit               = int64(TailBytes) + 64
)

type Hosts interface {
	Fence(ctx context.Context, host string) (ports.HostFence, bool, error)
	Connected(ctx context.Context, fence ports.HostFence) bool
	IsCurrent(ctx context.Context, fence ports.HostFence) bool
	RemotePath(ctx context.Context, fence ports.HostFence) string
}

type Deps struct {
	Store       *db.CoreStore
	Hosts       Hosts
	Exec        ports.HostExecPort
	Tasks       ports.BgTasks
	LiveSession func(ctx context.Context, run db.Run, pane string) (session string, bound, reachable bool)
	IdentityEnv func(ctx context.Context, host, name string) (map[string]string, bool)
	LaunchRev   func(bot db.Bot) string
	Now         func() time.Time
}

type Reader struct {
	d     Deps
	mu    sync.Mutex
	slots map[string]*pendingSlot
}

func New(d Deps) *Reader { return &Reader{d: d, slots: map[string]*pendingSlot{}} }

func Script(home, session string) string {
	return "python3 -c " + herdr.ShQuote(tailScript) + " " + herdr.ShQuote(home) + " " + herdr.ShQuote(session) + " " +
		herdr.ShQuote(strconv.FormatUint(TailBytes, 10))
}

func DeltaScript(home, session string, offset, capBytes uint64) string {
	return "python3 -c " + herdr.ShQuote(tailScript) + " " + herdr.ShQuote(home) + " " + herdr.ShQuote(session) + " " +
		herdr.ShQuote(strconv.FormatUint(capBytes, 10)) + " " + herdr.ShQuote(strconv.FormatUint(offset, 10))
}

func ParseDelta(out string) (*ports.RemoteRollout, bool) {
	rest, ok := strings.CutPrefix(out, "AM_ROLLOUT ")
	if !ok {
		return nil, false
	}
	header, text, ok := strings.Cut(rest, "\n")
	if !ok {
		return nil, false
	}
	next, err := strconv.ParseUint(header, 10, 64)
	if err != nil || uint64(len(text)) > TailBytes {
		return nil, false
	}
	return &ports.RemoteRollout{Text: text, Next: next}, true
}

func validSession(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func (r *Reader) Read(ctx context.Context, runID ports.RunID, botID ports.BotID, session ports.SessionID, offset *uint64, capBytes uint64) (*ports.RemoteRollout, bool, error) {
	var run *db.Run
	var bot *db.Bot
	var host string
	if err := r.d.Store.Read(func(q db.CoreConn) (err error) {
		if run, err = db.Fetch[db.Run](ctx, q, string(runID)); err != nil || run == nil {
			return err
		}
		if bot, err = db.Fetch[db.Bot](ctx, q, string(botID)); err != nil || bot == nil {
			return err
		}
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil || run == nil || bot == nil {
		return nil, false, nil
	}
	out, ok := r.RolloutRead(ctx, *bot, *run, host, string(session), offset, capBytes)
	return out, ok, nil
}

func (r *Reader) RolloutRead(ctx context.Context, bot db.Bot, run db.Run, host, session string, offset *uint64, capBytes uint64) (*ports.RemoteRollout, bool) {
	if !validSession(session) {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, ContextReadTimeout)
	defer cancel()
	fence, ok, err := r.d.Hosts.Fence(ctx, host)
	if err != nil || !ok || !r.d.Hosts.Connected(ctx, fence) || !r.current(ctx, bot, run, host, session) {
		return nil, false
	}
	home, ok := r.homeSetting(ctx, bot, run, host)
	if !ok {
		return nil, false
	}
	var from uint64
	if offset != nil {
		from = *offset
	}
	script := hosts.RemotePathPrefix(r.d.Hosts.RemotePath(ctx, fence)) + DeltaScript(home, session, from, capBytes)
	res, err := r.d.Exec.Exec(ports.WithExecOutputLimit(ctx, OutputLimit), fence, script, nil)
	if err != nil || ctx.Err() != nil || res.ExitCode != 0 || res.StdoutTruncated {
		return nil, false
	}
	if !r.d.Hosts.IsCurrent(ctx, fence) || !r.current(ctx, bot, run, host, session) {
		return nil, false
	}
	return ParseDelta(res.Stdout)
}

func botEnv(bot db.Bot) map[string]string {
	out := map[string]string{}
	_ = json.Unmarshal([]byte(bot.EnvJSON), &out)
	return out
}

func startedIdentity(run db.Run) (*string, bool) {
	if run.RuntimeIdentity == nil {
		return nil, false
	}
	v := strings.TrimSpace(*run.RuntimeIdentity)
	if v == "" {
		return nil, true
	}
	return &v, true
}

func (r *Reader) homeSetting(ctx context.Context, bot db.Bot, run db.Run, host string) (string, bool) {
	launched := bot
	if id, ok := startedIdentity(run); ok {
		launched.Identity = id
	}
	if run.LaunchRev == nil || *run.LaunchRev != r.d.LaunchRev(launched) {
		return "", false
	}
	var home *string
	if launched.Identity != nil && *launched.Identity != "" {
		env, ok := r.d.IdentityEnv(ctx, host, *launched.Identity)
		if !ok {
			return "", false
		}
		if v, ok := env["CODEX_HOME"]; ok {
			home = &v
		}
	}
	if v, ok := botEnv(bot)["CODEX_HOME"]; ok {
		home = &v
	}
	if home == nil {
		return defaultCodexHome, true
	}
	return *home, true
}

func (r *Reader) current(ctx context.Context, bot db.Bot, run db.Run, host, session string) bool {
	var now *db.Run
	var nowHost string
	if err := r.d.Store.Read(func(q db.CoreConn) (err error) {
		if now, err = db.Fetch[db.Run](ctx, q, run.ID); err != nil || now == nil {
			return err
		}
		nowHost, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil || now == nil {
		return false
	}
	if (now.State != "starting" && now.State != "running") || now.StartedAt != run.StartedAt || !eqp(now.PaneID, run.PaneID) || now.BotID != bot.ID {
		return false
	}
	if nowHost != host {
		return false
	}
	if run.PaneID == nil {
		return false
	}
	live, ok, reachable := r.d.LiveSession(ctx, run, *run.PaneID)
	if !reachable {
		return false
	}
	if !ok && now.NativeSessionID != nil {
		if v := strings.TrimSpace(*now.NativeSessionID); v != "" {
			live, ok = v, true
		}
	}
	if !ok {
		live, ok = now.UnconfirmedResume()
	}
	return ok && live == session
}

func eqp(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
