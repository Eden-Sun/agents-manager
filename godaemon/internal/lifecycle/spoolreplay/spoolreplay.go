package spoolreplay

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const (
	localHost = "local"
	spoolName = "hook-spool.jsonl"
	claimName = "hook-spool.jsonl.claim"
	stageName = "hook-spool.jsonl.replaying"
	lockName  = "hook-spool.lock"
	chunk     = 64 * 1024
)

type Processor interface {
	ProcessLocked(ctx context.Context, guard ports.BotLockGuard, body hookrecv.HookBody) error
}

type Hosts interface {
	Fence(ctx context.Context, host string) (ports.HostFence, bool)
	ConnectedRemotes(ctx context.Context) []string
}

type Deps struct {
	DB       *db.CoreStore
	FS       ports.LocalFS
	Exec     ports.HostExecPort
	Hosts    Hosts
	Locks    ports.BotLock
	Clock    ports.Clock
	Bg       ports.BgTasks
	Process  Processor
	Wake     func()
	DataDir  string
	Instance string
}

type Stuck struct {
	Rounds uint32
	Bytes  int64
}

type Replayer struct {
	Deps
	life  context.Context
	inbox hookinbox.Inbox

	gatesMu sync.Mutex
	gates   map[string]*hookrecv.DrainGate

	stuckMu   sync.Mutex
	stuck     map[string]Stuck
	stuckSink func(key string, v *ports.SpoolFoldStuck)

	claimed func(bot string)
}

func New(life context.Context, d Deps) *Replayer {
	return &Replayer{
		Deps: d, life: life, inbox: hookinbox.Inbox{DB: d.DB, Clock: d.Clock},
		gates: map[string]*hookrecv.DrainGate{}, stuck: map[string]Stuck{}, claimed: func(string) {},
	}
}

func (r *Replayer) botHost(ctx context.Context, bot string) (host string, err error) {
	err = r.DB.Read(func(q db.CoreConn) error {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	return host, err
}

func (r *Replayer) exists(ctx context.Context, path string) bool {
	_, err := r.FS.Stat(ctx, path)
	return err == nil
}

type handleReader struct {
	ctx context.Context
	h   ports.FileHandle
	off int64
}

func (h *handleReader) Read(p []byte) (int, error) {
	b, err := h.h.ReadAt(h.ctx, h.off, len(p))
	if err != nil {
		return 0, err
	}
	if len(b) == 0 {
		return 0, io.EOF
	}
	h.off += int64(len(b))
	return copy(p, b), nil
}

func (r *Replayer) fold(ctx context.Context, src, dst string) error {
	ctx = context.WithoutCancel(ctx)
	if !r.exists(ctx, src) {
		return nil
	}
	if !r.exists(ctx, dst) {
		return r.FS.Rename(ctx, src, dst)
	}
	from, err := r.FS.OpenFollow(ctx, src)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := r.FS.OpenAppendPrivate(ctx, dst)
	if err != nil {
		return err
	}
	defer to.Close()
	st, err := to.Stat(ctx)
	if err != nil {
		return err
	}
	if st.Len > 0 {
		last, err := to.ReadAt(ctx, st.Len-1, 1)
		if err != nil {
			return err
		}
		if string(last) != "\n" {
			if err := to.Append(ctx, []byte("\n")); err != nil {
				return err
			}
		}
	}
	for off := int64(0); ; {
		b, err := from.ReadAt(ctx, off, chunk)
		if err != nil {
			return err
		}
		if len(b) == 0 {
			break
		}
		if err := to.Append(ctx, b); err != nil {
			return err
		}
		off += int64(len(b))
	}
	if err := to.Sync(ctx); err != nil {
		return err
	}
	return r.FS.Remove(ctx, src)
}

func (r *Replayer) claim(ctx context.Context, dir, spool, claim string) error {
	lock, err := r.FS.LockExclusive(ctx, filepath.Join(dir, lockName))
	if err != nil {
		return err
	}
	defer lock.Close()
	return r.FS.Rename(context.WithoutCancel(ctx), spool, claim)
}

func (r *Replayer) accept(ctx context.Context, bot, line string, source hookinbox.Source) (bool, error) {
	body, err := hookrecv.DecodeHookBody(line)
	if err != nil {
		slog.Warn("unparseable spool line", "source", source, "record", hookrecv.SpoolLineLogContext(line))
		return false, nil
	}
	if body.BotID != bot {
		slog.Warn("spool line for a different bot; skipped", "source", source)
		return false, nil
	}
	if _, err := r.inbox.Accept(ctx, body, source); err != nil {
		return false, err
	}
	return true, nil
}

func (r *Replayer) replayLocked(ctx context.Context, bot string) (int, error) {
	if !ports.ValidID(bot) {
		return 0, ports.NewPortError(ports.PortInvalidInput, "invalid bot id `"+bot+"`")
	}
	dir := filepath.Join(r.DataDir, "bots", bot)
	spool, claim, stage := filepath.Join(dir, spoolName), filepath.Join(dir, claimName), filepath.Join(dir, stageName)
	if !r.exists(ctx, spool) && !r.exists(ctx, claim) && !r.exists(ctx, stage) {
		return 0, nil
	}
	if err := r.fold(ctx, claim, stage); err != nil {
		return 0, err
	}
	if r.exists(ctx, spool) {
		if err := r.claim(ctx, dir, spool, claim); err != nil {
			return 0, err
		}
		r.claimed(bot)
		if err := r.fold(ctx, claim, stage); err != nil {
			return 0, err
		}
	}
	if !r.exists(ctx, stage) {
		return 0, nil
	}
	n, err := r.acceptFile(ctx, bot, stage)
	if err != nil {
		return 0, err
	}
	_ = r.FS.Remove(ctx, stage)
	if n > 0 {
		r.Wake()
		slog.Info("hook spool accepted into the inbox", "bot_id", bot, "accepted", n)
	}
	return n, nil
}

func (r *Replayer) acceptFile(ctx context.Context, bot, path string) (int, error) {
	h, err := r.FS.OpenFollow(ctx, path)
	if err != nil {
		return 0, err
	}
	defer h.Close()
	reader := bufio.NewReaderSize(&handleReader{ctx: ctx, h: h}, chunk)
	n := 0
	for {
		raw, more, err := hookrecv.ReadSpoolLine(reader)
		if err != nil {
			return 0, err
		}
		if !more {
			return n, nil
		}
		if raw.Oversized {
			slog.Warn("oversized spool line dropped", "limit", hookrecv.MaxSpoolLine)
			continue
		}
		line := strings.TrimSpace(utf8lossy.String(raw.Bytes))
		if line == "" {
			continue
		}
		ok, err := r.accept(ctx, bot, line, hookinbox.SourceSpool)
		if err != nil {
			return 0, err
		}
		if ok {
			n++
		}
	}
}

func (r *Replayer) ReplaySpool(ctx context.Context, bot string) (int, error) {
	host, err := r.botHost(ctx, bot)
	if err != nil {
		return 0, err
	}
	if host != localHost {
		return r.DrainRemote(ctx, host, bot)
	}
	guard, err := r.Locks.LockBot(ctx, ports.BotID(bot))
	if err != nil {
		return 0, err
	}
	defer guard.Unlock()
	return r.replayLocked(ctx, bot)
}

func (r *Replayer) ReplaySpoolIfIdle(ctx context.Context, bot string) (n int, ran bool, err error) {
	guard, ok := r.Locks.TryLockBot(ports.BotID(bot))
	if !ok {
		return 0, false, nil
	}
	defer guard.Unlock()
	n, err = r.replayLocked(ctx, bot)
	return n, true, err
}

func (r *Replayer) CollectLocked(ctx context.Context, guard ports.BotLockGuard) (bool, error) {
	if !guard.Held() {
		return false, errors.New("collecting hooks needs the bot lock")
	}
	bot := string(guard.BotID())
	host, err := r.botHost(ctx, bot)
	if err != nil {
		return false, err
	}
	if host == localHost {
		if _, err := r.replayLocked(ctx, bot); err != nil {
			return false, err
		}
	} else {
		if _, connected := r.Hosts.Fence(ctx, host); !connected {
			return false, fmt.Errorf("host `%s` is not connected", host)
		}
		_, more, err := r.drainLocked(ctx, guard, host)
		if err != nil {
			return false, err
		}
		if _, stuck := r.FoldStuck(host, bot); stuck {
			return false, fmt.Errorf("the hook spool on `%s` is stuck", host)
		}
		if more {
			return false, nil
		}
	}
	pending := false
	err = r.DB.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT 1 FROM hook_events WHERE bot_id = ? AND processed_at IS NULL LIMIT 1", bot)
		if err != nil {
			return err
		}
		defer rows.Close()
		pending = rows.Next()
		return rows.Err()
	})
	return err == nil && !pending, err
}

func (r *Replayer) NoteFoldStuck(host, bot string, bytes *int64) {
	r.stuckMu.Lock()
	defer r.stuckMu.Unlock()
	key := host + "/" + bot
	if bytes == nil {
		delete(r.stuck, key)
		r.publishStuck(key, nil)
		return
	}
	s := Stuck{Rounds: r.stuck[key].Rounds + 1, Bytes: *bytes}
	r.stuck[key] = s
	slog.Warn("remote spool is stuck: the claimed copy cannot be folded or was returned truncated, so nothing new is being taken",
		"bot_id", bot, "host", host, "bytes", s.Bytes, "rounds", s.Rounds)
	r.publishStuck(key, &ports.SpoolFoldStuck{Rounds: s.Rounds, Bytes: s.Bytes})
}

func (r *Replayer) OnFoldStuck(f func(key string, v *ports.SpoolFoldStuck)) {
	r.stuckMu.Lock()
	defer r.stuckMu.Unlock()
	r.stuckSink = f
}

func (r *Replayer) publishStuck(key string, v *ports.SpoolFoldStuck) {
	if r.stuckSink != nil {
		r.stuckSink(key, v)
	}
}

func (r *Replayer) FoldStuck(host, bot string) (Stuck, bool) {
	r.stuckMu.Lock()
	defer r.stuckMu.Unlock()
	s, ok := r.stuck[host+"/"+bot]
	return s, ok
}

type truncatedOutput int64

func (truncatedOutput) Error() string {
	return "remote output was truncated; nothing is acknowledged"
}

func (r *Replayer) exec(ctx context.Context, fence ports.HostFence, script string) (string, error) {
	res, err := r.Exec.Exec(ctx, fence, script, nil)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("remote script failed (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if res.StdoutTruncated {
		return "", truncatedOutput(len(res.Stdout))
	}
	return res.Stdout, nil
}

func (r *Replayer) DrainRemote(ctx context.Context, host, bot string) (int, error) {
	if !ports.ValidID(bot) {
		return 0, ports.NewPortError(ports.PortInvalidInput, "invalid bot id `"+bot+"`")
	}
	guard, err := r.Locks.LockBot(ctx, ports.BotID(bot))
	if err != nil {
		return 0, err
	}
	defer guard.Unlock()
	n, _, err := r.drainLocked(ctx, guard, host)
	return n, err
}

func (r *Replayer) drainLocked(ctx context.Context, guard ports.BotLockGuard, host string) (int, bool, error) {
	bot := string(guard.BotID())
	root := hosts.RemoteRootFor(r.Instance, r.Instance != "")
	claim, err := hookrecv.ClaimScript(bot, root)
	if err != nil {
		return 0, false, err
	}
	ack, err := hookrecv.AckScript(bot, root)
	if err != nil {
		return 0, false, err
	}
	fence, connected := r.Hosts.Fence(ctx, host)
	if !connected {
		return 0, false, nil
	}
	start := r.Clock.MonoNow()
	total := 0
	for range 64 {
		text, err := r.fetchBatch(ctx, fence, claim, bot, root)
		if err != nil {
			var cut truncatedOutput
			if errors.As(err, &cut) {
				kept := int64(cut)
				r.NoteFoldStuck(host, bot, &kept)
			}
			return total, false, err
		}
		drained := hookrecv.ParseDrainOutput(utf8lossy.String([]byte(text)))
		r.NoteFoldStuck(host, bot, drained.StuckBytes)
		n := 0
		for _, line := range drained.Lines {
			ok, err := r.accept(ctx, bot, line, hookinbox.SourceRemote)
			if err != nil {
				return total, false, err
			}
			if ok {
				n++
			}
		}
		if n > 0 {
			r.Wake()
		}
		if _, err := r.exec(ctx, fence, ack); err != nil {
			return total, false, err
		}
		if drained.Status != nil {
			now := rstime.Time{Instant: r.Clock.Now()}.ISOMillis()
			if body, ok := hookrecv.StatusBody(bot, *drained.Status, now); ok {
				if err := r.Process.ProcessLocked(ctx, guard, body); err != nil {
					slog.Warn("remote statusline replay failed", "error", err)
				}
			} else {
				slog.Warn("unparseable remote hook-status.json; dropped", "bot_id", bot, "host", host)
			}
		}
		total += n
		if !drained.More {
			return total, false, nil
		}
		if time.Duration(r.Clock.MonoNow()-start) >= 10*time.Second {
			break
		}
	}
	return total, true, nil
}

func (r *Replayer) fetchBatch(ctx context.Context, fence ports.HostFence, claim, bot, root string) (string, error) {
	ctx = ports.WithExecOutputLimit(ctx, hookrecv.BatchBytes+64)
	text, err := r.exec(ctx, fence, claim)
	if err != nil || !strings.HasPrefix(text, "AM_BYTES ") {
		return text, err
	}
	header, first, ok := strings.Cut(text, "\n")
	size, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(header, "AM_BYTES ")))
	if !ok || err != nil || size <= hookrecv.BatchBytes || size > 2*hookrecv.MaxSpoolLine || len(first) != hookrecv.BatchBytes {
		return "", truncatedOutput(len(first))
	}
	var b strings.Builder
	b.WriteString(first)
	for b.Len() < size {
		script, err := hookrecv.BatchPartScript(bot, root, b.Len())
		if err != nil {
			return "", err
		}
		part, err := r.exec(ctx, fence, script)
		if err != nil {
			return "", err
		}
		if len(part) != min(hookrecv.BatchBytes, size-b.Len()) {
			return "", truncatedOutput(b.Len())
		}
		b.WriteString(part)
	}
	return b.String(), nil
}
