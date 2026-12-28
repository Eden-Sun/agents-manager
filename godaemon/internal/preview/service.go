package preview

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const RemoteUnreachableGrace = 120 * time.Second

type Events interface {
	Emit(ctx context.Context, kind string, data map[string]any)
}

type PreviewCfg struct {
	ProxyPort     *uint16
	PublicBaseURL *string
}

func (c PreviewCfg) Port() uint16 {
	if c.ProxyPort != nil && *c.ProxyPort != 0 {
		return *c.ProxyPort
	}
	return DefaultProxyPort
}

func (c PreviewCfg) Base() (string, bool) {
	if c.PublicBaseURL == nil {
		return "", false
	}
	b := strings.TrimRight(strings.TrimFunc(*c.PublicBaseURL, isRustWhitespace), "/")
	rest, ok := strings.CutPrefix(b, "https://")
	if !ok {
		rest, ok = strings.CutPrefix(b, "http://")
	}
	if !ok || rest == "" || strings.ContainsAny(rest, "/?#@") || strings.IndexFunc(rest, isRustWhitespace) >= 0 {
		return "", false
	}
	return b, true
}

type Settings interface {
	AllowLAN() bool
	Preview(ctx context.Context) PreviewCfg
}

type Envs interface {
	ForRun(ctx context.Context, run db.Run) (Env, error)
	Fallback() Env
	ForBot(ctx context.Context, botID string) (Env, bool)
	Remote(host string) Env
}

type Deps struct {
	Store        *db.CoreStore
	Envs         Envs
	Proxy        *Proxy
	Events       Events
	Settings     Settings
	Lifetime     context.Context
	SnapshotOnly bool
}

type Service struct {
	d           Deps
	gate        appstate.KeyedMutex[string]
	localSpawn  sync.Mutex
	rechecks    *Rechecks
	remoteOK    atomic.Bool
	autoWatch   bool
	poll        time.Duration
	runningPoll time.Duration

	mu          sync.Mutex
	unreachable map[string]time.Time
	watched     map[string]uint64
	watchSeq    uint64
	ticks       map[string]uint64
	wg          sync.WaitGroup
	stopping    bool
}

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Envs == nil || d.Proxy == nil || d.Events == nil || d.Settings == nil || d.Lifetime == nil {
		return nil, errors.New("preview.New：Store、Envs、Proxy、Events、Settings、Lifetime 必填")
	}
	return &Service{
		d:           d,
		rechecks:    NewRechecks(RecheckEveryMS),
		autoWatch:   true,
		poll:        time.Second,
		runningPoll: 5 * time.Second,
		unreachable: map[string]time.Time{},
		watched:     map[string]uint64{},
		ticks:       map[string]uint64{},
	}, nil
}

func (s *Service) EnableRemoteAttach()       { s.remoteOK.Store(true) }
func (s *Service) RemoteAttachEnabled() bool { return s.remoteOK.Load() }

func (s *Service) Wait() {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *Service) begin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping || s.d.Lifetime.Err() != nil {
		return false
	}
	s.wg.Add(1)
	return true
}

func isRemote(host string) bool { return host != db.LocalHost }

func (s *Service) noteUnreachable(botID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	since, ok := s.unreachable[botID]
	if !ok {
		since = time.Now()
		s.unreachable[botID] = since
	}
	return time.Since(since) >= RemoteUnreachableGrace
}

func (s *Service) clearUnreachable(botID string) {
	s.mu.Lock()
	delete(s.unreachable, botID)
	s.mu.Unlock()
}

func (s *Service) backdateUnreachable(botID string, by time.Duration) {
	s.mu.Lock()
	if t, ok := s.unreachable[botID]; ok {
		s.unreachable[botID] = t.Add(-by)
	}
	s.mu.Unlock()
}

func (s *Service) emitChanged(ctx context.Context, r Row) {
	s.d.Events.Emit(ctx, "preview_changed", map[string]any{"bot_id": r.BotID, "status": r.Status, "port": optInt(r.Port), "source": r.Source})
}

func upErr(err error) error { return upstreamErr(err.Error()) }

func elapsedSecs(startedAt *string) int64 {
	if startedAt == nil {
		return 0
	}
	t, ok := rstime.ParseRFC3339(*startedAt)
	if !ok {
		return 0
	}
	ts, tn := t.Split()
	now := time.Now()
	return ((now.Unix()-ts)*1_000_000_000 + int64(now.Nanosecond()-tn)) / 1_000_000_000
}

func (s *Service) readBot(ctx context.Context, botID string) (*db.Bot, error) {
	var b *db.Bot
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		b, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	})
	return b, err
}

func (s *Service) topLevelBot(ctx context.Context, botID string) (*db.Bot, error) {
	b, err := s.readBot(ctx, botID)
	if err != nil {
		return nil, upErr(err)
	}
	if b == nil || b.DeletedAt != nil {
		return nil, notFoundErr("bot")
	}
	return b, nil
}

func (s *Service) handedOffTo(ctx context.Context, botID string) (*string, error) {
	var to *string
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		to, err = db.BotHandedOffTo(ctx, q, botID)
		return err
	})
	return to, err
}

func (s *Service) refuseHandedOff(ctx context.Context, botID string) error {
	to, err := s.handedOffTo(ctx, botID)
	if err != nil {
		return upstreamErr(fmt.Sprintf("cannot tell whether bot `%s` was handed off: %v", botID, err))
	}
	if to == nil {
		return nil
	}
	return conflictErr("handed_off", map[string]any{
		"bot_id": botID, "handed_off_to": *to,
		"message": fmt.Sprintf("這個專案已移交給 %s 的 daemon 管理，這裡不替它開、關、送 prompt 或操作 pane；要收回請先清掉專案的「已移交」。", *to),
	})
}

func (s *Service) botIsHandedOff(ctx context.Context, botID string) bool {
	to, err := s.handedOffTo(ctx, botID)
	if err != nil {
		slog.Warn("preview: cannot verify project ownership; leaving the preview untouched", "bot", botID, "error", err)
		return true
	}
	if to != nil {
		slog.Info("preview: leaving a handed-off bot and pane untouched", "bot", botID, "handed_off_to", *to)
		return true
	}
	return false
}

func (s *Service) botHost(ctx context.Context, botID string) (string, error) {
	var h string
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		h, err = db.BotHost(ctx, q, botID)
		return err
	})
	return h, err
}

func (s *Service) activeRun(ctx context.Context, botID string) (*db.Run, error) {
	var r *db.Run
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		r, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	return r, err
}

func (s *Service) baseDir(ctx context.Context, bot *db.Bot) (string, error) {
	var p *db.Project
	if err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		p, err = db.ProjectByID(ctx, q, bot.ProjectID)
		return err
	}); err != nil {
		return "", upErr(err)
	}
	if p == nil {
		return "", notFoundErr("project")
	}
	if bot.Cwd != nil && strings.TrimFunc(*bot.Cwd, isRustWhitespace) != "" {
		return *bot.Cwd, nil
	}
	return p.Path, nil
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func listSubdirs(d string) []string {
	ents, err := os.ReadDir(d)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, joinPath(d, e.Name()))
		}
	}
	return out
}

func (s *Service) candidatesOf(ctx context.Context, bot *db.Bot) ([]string, []string, error) {
	cwd, err := s.baseDir(ctx, bot)
	if err != nil {
		return nil, nil, err
	}
	c, tried := DetectDirs(cwd, isFile, listSubdirs, func(d string) bool { _, ok := readDevScript(d); return ok })
	return c, tried, nil
}

func (s *Service) remoteEnv(host string) Env { return s.d.Envs.Remote(host) }

func (s *Service) hostEnv(host string) Env {
	if isRemote(host) {
		return s.remoteEnv(host)
	}
	return s.d.Envs.Fallback()
}

func (s *Service) listeningWindow(ctx context.Context, env Env) map[uint16]bool {
	type res struct {
		port uint16
		on   bool
	}
	ch := make(chan res, PortSpan)
	for p := PortStart; p < PortStart+PortSpan; p++ {
		go func(p uint16) { ch <- res{p, env.PortListening(ctx, p)} }(p)
	}
	out := map[uint16]bool{}
	for i := uint16(0); i < PortSpan; i++ {
		r := <-ch
		if r.on {
			out[r.port] = true
		}
	}
	return out
}

func kindFor(dev *string) string {
	if dev == nil {
		return "vite"
	}
	if k, ok := DevKind(*dev); ok {
		return k
	}
	return "unknown"
}

type otherEntry struct {
	rel  Relation
	repo string
	p    ViteProc
}

func (s *Service) decorated(ctx context.Context, bot *db.Bot, body map[string]any, live bool) (map[string]any, error) {
	host, recorded := body["host"].(string)
	if !s.d.SnapshotOnly || !recorded {
		var err error
		host, err = s.botHost(ctx, bot.ID)
		if err != nil {
			return nil, upErr(err)
		}
	}
	remote := isRemote(host)
	body["lan"] = s.d.Settings.AllowLAN()
	body["host"] = host
	body["remote"] = remote
	body["spawn_supported"] = !remote && !s.d.SnapshotOnly
	if s.d.SnapshotOnly {
		body["candidates"] = []any{}
		body["candidate_info"] = []any{}
		body["others"] = []any{}
		return body, nil
	}
	var cands []string
	if !remote {
		c, _, err := s.candidatesOf(ctx, bot)
		if err != nil {
			return nil, err
		}
		cands = c
	}
	var env Env
	if remote {
		env = s.remoteEnv(host)
	} else {
		env = s.d.Envs.Fallback()
		if run, err := s.activeRun(ctx, bot.ID); err == nil && run != nil {
			if e, err := s.d.Envs.ForRun(ctx, *run); err == nil {
				env = e
			}
		}
	}
	devs := make([]*string, len(cands))
	anyMissing := false
	for i, c := range cands {
		if d, ok := readDevScript(c); ok {
			devs[i] = &d
		} else {
			anyMissing = true
		}
	}
	port := PortStart
	if anyMissing {
		taken, err := takenPorts(ctx, s.d.Store)
		if err != nil {
			taken = map[uint16]bool{}
		}
		if p, ok := PickPort(taken, s.listeningWindow(ctx, env)); ok {
			port = p
		}
	}
	info := make([]any, 0, len(cands))
	for i, c := range cands {
		info = append(info, map[string]any{"dir": c, "command": RunCommand(devs[i], kindFor(devs[i]), s.d.Settings.AllowLAN(), port)})
	}
	var others []otherEntry
	if !live && (!remote || s.RemoteAttachEnabled()) {
		base, err := s.baseDir(ctx, bot)
		if err != nil {
			return nil, err
		}
		scan, _ := env.ScanServers(ctx, projectRoots(ctx, s.d.Store, host))
		var mine *RepoKey
		if k, ok := env.RepoKey(ctx, base); ok {
			mine = &k
		}
		var same []string
		if remote {
			same = RemoteSameDirs(base, scan)
		} else {
			same = append(same, cands...)
		}
		same = append(same, base)
		for _, p := range scan {
			var key *RepoKey
			if k, ok := env.RepoKey(ctx, p.Cwd); ok {
				key = &k
			}
			others = append(others, otherEntry{RelationOf(p, same, mine, key), RepoName(key, p.Cwd), p})
		}
		sort.SliceStable(others, func(i, j int) bool {
			if others[i].rel != others[j].rel {
				return others[i].rel < others[j].rel
			}
			return others[i].p.Port < others[j].p.Port
		})
	}
	cl := make([]any, 0, len(cands))
	for _, c := range cands {
		cl = append(cl, c)
	}
	body["candidates"] = cl
	if !live {
		if len(info) > 0 {
			body["command"] = info[0].(map[string]any)["command"]
		} else {
			body["command"] = nil
		}
	}
	body["candidate_info"] = info
	ol := make([]any, 0, len(others))
	for _, o := range others {
		ol = append(ol, map[string]any{"port": o.p.Port, "dir": o.p.Cwd, "pid": o.p.PID, "kind": o.p.Kind, "relation": o.rel.String(), "repo": o.repo})
	}
	body["others"] = ol
	return body, nil
}

func (s *Service) Get(ctx context.Context, botID string) (map[string]any, error) {
	bot, err := s.topLevelBot(ctx, botID)
	if err != nil {
		return nil, err
	}
	if err := s.refuseHandedOff(ctx, botID); err != nil {
		return nil, err
	}
	body, live := s.refreshedBody(ctx, botID)
	return s.decorated(ctx, bot, body, live)
}

func (s *Service) refreshedBody(ctx context.Context, botID string) (map[string]any, bool) {
	defer s.gate.Lock(botID)()
	r := s.refreshLocked(ctx, botID)
	live := r != nil && r.status().IsLive()
	if live && s.autoWatch && !s.d.SnapshotOnly {
		s.spawnWatcher(botID)
	}
	if r == nil {
		return offBody(), live
	}
	return r.Body(), live
}

type StartReq struct {
	Mode *string
	Port *uint16
	Dir  *string
	PID  *int32
}

type mode int

const (
	modeAuto mode = iota
	modeAttach
	modeSpawn
)

func (s *Service) Start(ctx context.Context, botID string, req StartReq) (map[string]any, error) {
	if s.d.SnapshotOnly {
		return nil, conflictErr("preview_unavailable", nil)
	}
	if !s.begin() {
		return nil, &ports.LcError{Kind: ports.LcUnavailable, Message: "preview is shutting down"}
	}
	defer s.wg.Done()
	defer s.gate.Lock(botID)()
	bot, err := s.topLevelBot(ctx, botID)
	if err != nil {
		return nil, err
	}
	if err := s.refuseHandedOff(ctx, botID); err != nil {
		return nil, err
	}
	if bot.ParentBotID != nil || bot.ManagedBy != "user" {
		return nil, conflictErr("not_top_level", map[string]any{"bot_id": botID})
	}
	if err := lcaux.RefuseDefaultSession(*bot); err != nil {
		return nil, err
	}
	host, err := s.botHost(ctx, botID)
	if err != nil {
		return nil, upErr(err)
	}
	remote := isRemote(host)
	if remote && !s.RemoteAttachEnabled() {
		return nil, conflictErr("remote_host", map[string]any{"bot_id": botID, "host": host})
	}
	remoteSpawn := func() error {
		return conflictErr("remote_spawn_unsupported", map[string]any{"bot_id": botID, "host": host, "message": "遠端主機的預覽目前只能接上已經在跑的 dev server；由 AG Man 起新的要等第二期"})
	}
	m := modeAuto
	if req.Mode != nil {
		switch *req.Mode {
		case "auto":
		case "attach":
			m = modeAttach
		case "spawn":
			m = modeSpawn
		default:
			return nil, badErr(fmt.Sprintf("mode 只能是 auto／attach／spawn，收到 `%s`", *req.Mode))
		}
	}
	if m == modeAttach && req.Port == nil {
		return nil, badErr("mode=attach 必須帶 port")
	}
	if remote && m == modeSpawn {
		return nil, remoteSpawn()
	}
	explicit := m != modeAuto || req.Port != nil || req.Dir != nil
	if r := s.refreshLocked(ctx, botID); r != nil {
		st := r.status()
		if st.IsLive() {
			if !explicit {
				if s.autoWatch {
					s.spawnWatcher(botID)
				}
				return s.decorated(ctx, bot, r.Body(), true)
			}
			if stopped := s.disconnectLocked(ctx, *r); stopped == nil || stopped.tracked() {
				return nil, conflictErr("preview_stop_failed", map[string]any{"bot_id": botID})
			}
		} else if st == StatusFailed {
			if stopped := s.disconnectLocked(ctx, *r); stopped == nil || stopped.tracked() {
				return nil, conflictErr("preview_stop_failed", map[string]any{"bot_id": botID})
			}
		}
	}
	var cands, tried []string
	if !remote {
		cands, tried, err = s.candidatesOf(ctx, bot)
		if err != nil {
			return nil, err
		}
	}
	run, err := s.activeRun(ctx, botID)
	if err != nil {
		return nil, upErr(err)
	}
	var env Env
	switch {
	case remote:
		env = s.remoteEnv(host)
	case run != nil:
		env, err = s.d.Envs.ForRun(ctx, *run)
		if err != nil {
			return nil, err
		}
	default:
		env = s.d.Envs.Fallback()
	}
	scan, _ := env.ScanServers(ctx, projectRoots(ctx, s.d.Store, host))

	var attachTo *ViteProc
	switch m {
	case modeAttach:
		port := *req.Port
		for i := range scan {
			if scan[i].Port == port {
				p := scan[i]
				attachTo = &p
				break
			}
		}
		if attachTo == nil {
			return nil, conflictErr("not_vite", map[string]any{"bot_id": botID, "port": port})
		}
		if (req.PID != nil && *req.PID != attachTo.PID) || (req.Dir != nil && norm(*req.Dir) != norm(attachTo.Cwd)) {
			return nil, conflictErr("stale_selection", map[string]any{"bot_id": botID, "port": port, "pid": attachTo.PID, "dir": attachTo.Cwd})
		}
	case modeAuto:
		var pool []string
		switch {
		case req.Dir != nil:
			hit := ""
			for _, c := range cands {
				if norm(c) == norm(*req.Dir) {
					hit = c
					break
				}
			}
			if hit == "" {
				return nil, badErr(fmt.Sprintf("dir `%s` 不是這顆 bot 的 dev server 候選目錄", *req.Dir))
			}
			pool = []string{hit}
		case remote:
			base, err := s.baseDir(ctx, bot)
			if err != nil {
				return nil, err
			}
			pool = RemoteSameDirs(base, scan)
		default:
			base, err := s.baseDir(ctx, bot)
			if err != nil {
				return nil, err
			}
			pool = append(append(pool, cands...), base)
		}
		attachTo, _ = Classify(scan, pool)
	case modeSpawn:
	}
	if attachTo != nil {
		p := *attachTo
		if remote {
			if _, err := s.d.Proxy.Open(ctx, botID, host, p.Port); err != nil {
				return nil, err
			}
		}
		now := db.Now()
		port, pid, dir, kind := int64(p.Port), int64(p.PID), p.Cwd, p.Kind
		r := Row{BotID: botID, Host: host, Port: &port, Dir: &dir, Status: StatusRunning.String(), StartedAt: &now, UpdatedAt: now, Source: SourceAttached, PID: &pid, Kind: &kind}
		if err := put(ctx, s.d.Store, r); err != nil {
			s.d.Proxy.CloseFor(ctx, botID)
			return nil, upErr(err)
		}
		s.emitChanged(ctx, r)
		if s.autoWatch {
			s.spawnWatcher(botID)
		}
		return s.decorated(ctx, bot, r.Body(), true)
	}
	if remote {
		return nil, remoteSpawn()
	}
	if cands == nil {
		list := make([]any, len(tried))
		for i, t := range tried {
			list[i] = t
		}
		return nil, conflictErr("no_vite_config", map[string]any{"bot_id": botID, "tried": list})
	}
	dir := cands[0]
	if req.Dir != nil {
		dir = ""
		for _, c := range cands {
			if norm(c) == norm(*req.Dir) {
				dir = c
				break
			}
		}
		if dir == "" {
			return nil, badErr(fmt.Sprintf("dir `%s` 不是這顆 bot 的 dev server 候選目錄", *req.Dir))
		}
	}
	if run == nil || run.State != "running" || run.PaneID == nil {
		return nil, conflictErr("bot_not_running", map[string]any{"bot_id": botID})
	}
	var dev *string
	if d, ok := readDevScript(dir); ok {
		dev = &d
	}
	r, err := s.spawnLocal(ctx, botID, host, dir, *run.PaneID, dev, env)
	if err != nil {
		return nil, err
	}
	s.emitChanged(ctx, r)
	if s.autoWatch {
		s.spawnWatcher(botID)
	}
	return s.decorated(ctx, bot, r.Body(), true)
}

func (s *Service) spawnLocal(ctx context.Context, botID, host, dir, target string, dev *string, env Env) (Row, error) {
	s.localSpawn.Lock()
	defer s.localSpawn.Unlock()
	var port *int64
	if dev == nil {
		taken, err := takenPorts(ctx, s.d.Store)
		if err != nil {
			return Row{}, upErr(err)
		}
		p, ok := PickPort(taken, s.listeningWindow(ctx, env))
		if !ok {
			return Row{}, conflictErr("no_free_port", map[string]any{"from": PortStart, "span": PortSpan})
		}
		v := int64(p)
		port = &v
	}
	kind := kindFor(dev)
	cmdPort := PortStart
	if port != nil {
		cmdPort = uint16(*port)
	}
	cmd := RunCommand(dev, kind, s.d.Settings.AllowLAN(), cmdPort)
	paneID, err := env.Spawn(ctx, target, dir, cmd)
	if err != nil {
		return Row{}, upErr(err)
	}
	now := db.Now()
	r := Row{BotID: botID, Host: host, PaneID: &paneID, Port: port, Dir: &dir, Status: StatusStarting.String(), StartedAt: &now, UpdatedAt: now, Source: SourceSpawned, Kind: &kind, Command: &cmd}
	if err := put(ctx, s.d.Store, r); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupWait)
		defer cancel()
		if !env.ClosePane(cleanup, paneID) {
			slog.Warn("preview: cannot close an unregistered pane", "pane", paneID)
		}
		return Row{}, upErr(err)
	}
	return r, nil
}

func (s *Service) disconnectLocked(ctx context.Context, r Row) *Row {
	s.rechecks.Forget(r.BotID)
	s.clearUnreachable(r.BotID)
	if !s.closeRowPane(ctx, r) {
		slog.Warn("preview: cannot tell which herdr session owns the pane; leaving the preview as is", "bot", r.BotID)
		return &r
	}
	if r.RestrictionPending() {
		env := s.d.Envs.Fallback()
		released := false
		if ports, _, ok := r.pendingPortsAndError(); ok {
			released = restrictionPortsReleased(ctx, env, ports)
		}
		if !released {
			waiting := r
			waiting.PaneID = nil
			return s.recordRefresh(ctx, r, waiting)
		}
	}
	off := r
	off.PaneID, off.Status, off.Error, off.UpdatedAt = nil, StatusOff.String(), nil, db.Now()
	if err := put(ctx, s.d.Store, off); err != nil {
		slog.Warn("preview: cannot mark the preview off", "bot", off.BotID, "error", err)
		return nil
	}
	s.emitChanged(ctx, off)
	return &off
}

func (s *Service) Stop(ctx context.Context, botID string) (map[string]any, error) {
	if !s.begin() {
		return nil, &ports.LcError{Kind: ports.LcUnavailable, Message: "preview is shutting down"}
	}
	defer s.wg.Done()
	if _, err := s.topLevelBot(ctx, botID); err != nil {
		return nil, err
	}
	if err := s.refuseHandedOff(ctx, botID); err != nil {
		return nil, err
	}
	if !s.stopForBot(ctx, botID) {
		return nil, conflictErr("preview_stop_failed", map[string]any{"bot_id": botID})
	}
	body := offBody()
	body["lan"] = s.d.Settings.AllowLAN()
	return body, nil
}

func (s *Service) StopForBot(ctx context.Context, botID string) bool {
	if !s.begin() {
		return false
	}
	defer s.wg.Done()
	return s.stopForBot(ctx, botID)
}

func (s *Service) stopForBot(ctx context.Context, botID string) bool {
	if s.d.SnapshotOnly || s.botIsHandedOff(ctx, botID) {
		return false
	}
	defer s.gate.Lock(botID)()
	r, err := loadRow(ctx, s.d.Store, botID)
	if err != nil {
		slog.Warn("preview: cannot read the preview row while stopping the bot", "bot", botID, "error", err)
		return false
	}
	if r == nil || r.status() == StatusOff {
		return true
	}
	out := s.disconnectLocked(ctx, *r)
	return out != nil && out.status() == StatusOff
}

func (s *Service) closeRowPane(ctx context.Context, r Row) bool {
	if s.botIsHandedOff(ctx, r.BotID) {
		return false
	}
	if r.attached() {
		s.d.Proxy.CloseFor(ctx, r.BotID)
		return true
	}
	if r.PaneID == nil {
		return true
	}
	pane := *r.PaneID
	reused, err := paneReused(ctx, s.d.Store, r.Host, pane, r.UpdatedAt)
	if err != nil {
		slog.Warn("preview: cannot verify whether the pane ID was reused; leaving the preview unchanged", "bot", r.BotID, "pane", pane, "error", err)
		return false
	}
	if reused {
		slog.Info("preview: pane ID has been reused; leaving the current pane untouched", "bot", r.BotID, "pane", pane)
		return true
	}
	run, err := s.activeRun(ctx, r.BotID)
	if err != nil {
		slog.Warn("preview: cannot read the active run while closing the preview pane", "bot", r.BotID, "error", err)
		return false
	}
	var env Env
	ok := false
	if run != nil {
		if e, err := s.d.Envs.ForRun(ctx, *run); err == nil {
			env, ok = e, true
		}
	} else {
		env, ok = s.d.Envs.ForBot(ctx, r.BotID)
	}
	if !ok || env == nil {
		slog.Warn("preview: no herdr session available for the pane's owner; not closing through another session", "bot", r.BotID)
		return false
	}
	return env.ClosePane(ctx, pane)
}

func (s *Service) ReconcileAll(ctx context.Context) {
	if s.d.SnapshotOnly {
		return
	}
	rows, err := liveRows(ctx, s.d.Store)
	if err != nil {
		slog.Warn("preview: cannot read bot_previews at startup", "error", err)
		return
	}
	for _, r := range rows {
		if s.botIsHandedOff(ctx, r.BotID) {
			continue
		}
		unlock := s.gate.Lock(r.BotID)
		if now := s.refreshLocked(ctx, r.BotID); now != nil && now.tracked() {
			s.spawnWatcher(r.BotID)
		}
		unlock()
	}
}

func (s *Service) RestrictLocalPreviews(ctx context.Context) {
	if s.d.SnapshotOnly {
		return
	}
	s.localSpawn.Lock()
	rows, err := liveRows(ctx, s.d.Store)
	s.localSpawn.Unlock()
	if err != nil {
		slog.Warn("could not check running previews after external access was disabled", "error", err)
		return
	}
	for _, r := range rows {
		if r.Host != db.LocalHost || r.Source != SourceSpawned {
			continue
		}
		unlock := s.gate.Lock(r.BotID)
		if !s.d.Settings.AllowLAN() {
			s.rechecks.Forget(r.BotID)
			_ = s.refreshLocked(ctx, r.BotID)
		}
		unlock()
	}
}

type identity int

const (
	identitySame identity = iota
	identityRebound
	identityLost
	identityUnknown
)

func (s *Service) attachedIdentity(ctx context.Context, env Env, r Row, port uint16) (identity, int64) {
	if r.PID == nil || r.Dir == nil {
		return identityUnknown, 0
	}
	all, ok := env.ScanServers(ctx, projectRoots(ctx, s.d.Store, r.Host))
	if !ok {
		return identityUnknown, 0
	}
	for _, p := range all {
		if p.Port != port {
			continue
		}
		switch {
		case int64(p.PID) == *r.PID:
			return identitySame, 0
		case norm(p.Cwd) == norm(*r.Dir):
			return identityRebound, int64(p.PID)
		}
		return identityLost, 0
	}
	return identityLost, 0
}

func (s *Service) refreshLocked(ctx context.Context, botID string) *Row {
	rp, err := loadRow(ctx, s.d.Store, botID)
	if err != nil {
		slog.Warn("preview: cannot read the preview row", "bot", botID, "error", err)
		return nil
	}
	if s.d.SnapshotOnly || rp == nil {
		return rp
	}
	r := *rp
	if r.RestrictionPending() {
		ports, errText, ok := r.pendingPortsAndError()
		if !ok {
			return &r
		}
		env := s.d.Envs.Fallback()
		closed := r.PaneID == nil || s.tryClosePreviewPane(ctx, r)
		if !closed {
			return &r
		}
		released := restrictionPortsReleased(ctx, env, ports)
		if released || r.PaneID != nil {
			updated := r
			if released {
				e := errText
				updated.Error = &e
			}
			updated.PaneID = nil
			return s.recordRefresh(ctx, r, updated)
		}
		return &r
	}
	if !r.status().IsLive() {
		return &r
	}
	attached := r.attached()
	if attached && isRemote(r.Host) && r.Port != nil {
		if ok := s.d.Proxy.Ensure(ctx, botID, r.Host, uint16(*r.Port)); ok != nil && !*ok {
			slog.Warn("preview: cannot re-open the SSH forward to the remote dev server; disconnecting", "bot", botID, "host", r.Host)
			return s.disconnectLocked(ctx, r)
		}
	}
	run, err := s.activeRun(ctx, botID)
	if err != nil {
		if !attached {
			slog.Warn("preview: cannot read the active run; leaving the preview as is", "bot", botID, "error", err)
			return &r
		}
		run = nil
	}
	if run == nil && !attached {
		return s.disconnectLocked(ctx, r)
	}
	var env Env
	if run != nil && !attached {
		env, err = s.d.Envs.ForRun(ctx, *run)
		if err != nil {
			slog.Warn("preview: no herdr session for the run; leaving the preview as is", "bot", botID, "error", err)
			return &r
		}
	} else {
		env = s.hostEnv(r.Host)
	}
	port := r.Port
	var rebind *int64
	var listeners []Listener
	haveListeners := false
	var paneAlive *bool
	var listening bool
	switch {
	case r.PaneID != nil && r.Port != nil:
		paneAlive, listening = env.PaneAlive(ctx, *r.PaneID), env.PortListening(ctx, uint16(*r.Port))
	case r.PaneID != nil && r.Port == nil && !attached:
		alive := env.PaneAlive(ctx, *r.PaneID)
		socks, ok := env.PaneListeners(ctx, *r.PaneID)
		if !ok && (alive == nil || *alive) {
			return &r
		}
		port = nil
		for _, l := range socks {
			v := int64(l.Port)
			if port == nil || v < *port {
				port = &v
			}
		}
		listeners, haveListeners = socks, true
		paneAlive, listening = alive, port != nil
	case r.PaneID == nil && r.Port != nil && attached:
		p := uint16(*r.Port)
		st := env.PortState(ctx, p)
		if st == nil {
			if !s.noteUnreachable(botID) {
				return &r
			}
			slog.Warn("preview: the attached dev server has been unreachable for too long; disconnecting", "bot", botID, "host", r.Host)
			why := fmt.Sprintf("連不上 %s 超過 %d 秒（SSH 問不到），已斷開預覽；遠端 dev server 沒有被動到", r.Host, int64(RemoteUnreachableGrace/time.Second))
			return s.markUnreachableOff(ctx, r, &why)
		}
		s.clearUnreachable(botID)
		up := *st
		if up && r.status() == StatusRunning {
			switch id, pid := s.attachedIdentity(ctx, env, r, p); id {
			case identityLost:
				up = false
			case identityRebound:
				rebind = &pid
			case identitySame, identityUnknown:
			}
		}
		paneAlive, listening = nil, up
	case r.Port != nil:
		paneAlive, listening = boolPtr(false), env.PortListening(ctx, uint16(*r.Port))
	default:
		paneAlive, listening = boolPtr(false), false
	}
	next := NextStatus(r.status(), attached, Observed{PaneAlive: paneAlive, Listening: listening}, elapsedSecs(r.StartedAt))
	becomingRunning := next.Move && next.To == StatusRunning
	forcedError := ""
	var exposedPorts []uint16
	if !attached && r.Source == SourceSpawned && !s.d.Settings.AllowLAN() && (becomingRunning || s.rechecks.Take(botID, db.Now())) {
		if !haveListeners && r.PaneID != nil {
			listeners, haveListeners = env.PaneListeners(ctx, *r.PaneID)
		}
		var exposed []Listener
		if haveListeners {
			for _, l := range listeners {
				if !IsLoopback(l.Addr) {
					exposed = append(exposed, l)
				}
			}
		}
		if len(exposed) > 0 {
			addr := exposed[0].Addr
			slog.Warn("preview: the dev server bound a non-loopback address while allow_lan is off; failing it", "bot", botID, "addr", addr)
			forcedError = fmt.Sprintf("dev server 綁在 %s，不是 loopback；daemon 的 allow_lan 是關的，不能讓預覽對外聽（issue #434）。改專案的 dev script／設定檔綁 %s，或開 allow_lan", addr, Loopback)
			seen := map[uint16]bool{}
			for _, l := range exposed {
				if !seen[l.Port] {
					seen[l.Port] = true
					exposedPorts = append(exposedPorts, l.Port)
				}
			}
			sort.Slice(exposedPorts, func(i, j int) bool { return exposedPorts[i] < exposedPorts[j] })
			next = to(StatusFailed, "bind_not_loopback")
		}
	}
	if !next.Move {
		if rebind == nil {
			return &r
		}
		updated := r
		updated.PID, updated.UpdatedAt = rebind, db.Now()
		if err := put(ctx, s.d.Store, updated); err != nil {
			slog.Warn("preview: cannot record the re-attached pid", "bot", botID, "error", err)
			return &r
		}
		s.emitChanged(ctx, updated)
		return &updated
	}
	var errText *string
	if next.To == StatusFailed && next.Why != "" {
		tail := ""
		if r.PaneID != nil && (paneAlive == nil || *paneAlive) {
			tail = env.PaneTail(ctx, *r.PaneID)
		}
		base := next.Why
		if forcedError != "" {
			base = forcedError
		}
		e := base
		if strings.TrimFunc(tail, isRustWhitespace) != "" {
			e = base + "\n" + strings.TrimRightFunc(tail, isRustWhitespace)
		}
		errText = &e
	}
	if next.To != StatusRunning {
		s.rechecks.Forget(botID)
	}
	closed, pending := false, false
	if len(exposedPorts) > 0 {
		c, released := s.restrictExposedPreview(ctx, r, env, exposedPorts)
		closed, pending = c, !c || !released
	} else {
		closed = next.To == StatusOff && s.closeRowPane(ctx, r)
	}
	if next.To == StatusOff && !closed {
		return &r
	}
	paneID := r.PaneID
	if closed {
		paneID = nil
	}
	if errText != nil && pending {
		e := restrictionPending + portsList(exposedPorts) + "\n" + *errText
		errText = &e
	}
	updatedAt := db.Now()
	if pending && !closed {
		updatedAt = r.UpdatedAt
	}
	updated := r
	updated.Status, updated.Error, updated.PaneID, updated.Port, updated.UpdatedAt = next.To.String(), errText, paneID, port, updatedAt
	out := s.recordRefresh(ctx, r, updated)
	if out != nil && out.RestrictionPending() {
		s.spawnWatcher(botID)
	}
	return out
}

func (s *Service) restrictExposedPreview(ctx context.Context, r Row, env Env, ports []uint16) (bool, bool) {
	closed, released := false, false
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return closed, released
			case <-time.After(100 * time.Millisecond):
			}
		}
		if !closed {
			closed = s.tryClosePreviewPane(ctx, r)
		}
		released = restrictionPortsReleased(ctx, env, ports)
		if closed && released {
			break
		}
	}
	return closed, released
}

func withTimeout(ctx context.Context, d time.Duration, fn func(context.Context) bool) bool {
	c, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		defer gosafe.Recover("preview.withTimeout")
		done <- fn(c)
	}()
	select {
	case v := <-done:
		return v
	case <-c.Done():
		return false
	}
}

func (s *Service) tryClosePreviewPane(ctx context.Context, r Row) bool {
	return withTimeout(ctx, 500*time.Millisecond, func(c context.Context) bool { return s.closeRowPane(c, r) })
}

func restrictionPortsReleased(ctx context.Context, env Env, ports []uint16) bool {
	return withTimeout(ctx, 200*time.Millisecond, func(c context.Context) bool {
		for _, p := range ports {
			if !env.PortReleased(c, p) {
				return false
			}
		}
		return true
	})
}

func (s *Service) recordRefresh(ctx context.Context, r, updated Row) *Row {
	if err := put(ctx, s.d.Store, updated); err != nil {
		slog.Warn("preview: cannot record the new preview status", "bot", r.BotID, "error", err)
		return &r
	}
	s.emitChanged(ctx, updated)
	return &updated
}

func (s *Service) markUnreachableOff(ctx context.Context, r Row, errText *string) *Row {
	s.rechecks.Forget(r.BotID)
	s.d.Proxy.CloseFor(ctx, r.BotID)
	s.clearUnreachable(r.BotID)
	off := r
	off.PaneID, off.Status, off.Error, off.UpdatedAt = nil, StatusOff.String(), errText, db.Now()
	if err := put(ctx, s.d.Store, off); err != nil {
		slog.Warn("preview: cannot mark the unreachable preview off", "bot", off.BotID, "error", err)
		return &r
	}
	s.emitChanged(ctx, off)
	return &off
}

func (s *Service) isWatched(botID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.watched[botID]
	return ok
}

func (s *Service) watcherTicks(botID string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ticks[botID]
}

func (s *Service) unwatch(botID string, gen uint64) {
	s.mu.Lock()
	if s.watched[botID] == gen {
		delete(s.watched, botID)
	}
	s.mu.Unlock()
}

func (s *Service) spawnWatcher(botID string) bool {
	s.mu.Lock()
	if _, ok := s.watched[botID]; ok || s.stopping || s.d.Lifetime.Err() != nil {
		s.mu.Unlock()
		return false
	}
	s.wg.Add(1)
	s.watchSeq++
	gen := s.watchSeq
	s.watched[botID] = gen
	s.mu.Unlock()
	ctx := s.d.Lifetime
	go func() {
		defer gosafe.Recover("preview.Service.spawnWatcher")
		defer s.wg.Done()
		defer s.unwatch(botID, gen)
		wait := s.poll
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if !s.watchTick(ctx, botID, gen, &wait) {
				return
			}
		}
	}()
	return true
}

func (s *Service) watchTick(ctx context.Context, botID string, gen uint64, wait *time.Duration) bool {
	defer s.gate.Lock(botID)()
	if ctx.Err() != nil {
		return false
	}
	if s.botIsHandedOff(ctx, botID) {
		s.unwatch(botID, gen)
		return false
	}
	s.mu.Lock()
	s.ticks[botID]++
	s.mu.Unlock()
	var next Status
	keep := true
	r, err := loadRow(ctx, s.d.Store, botID)
	switch {
	case err != nil:
		next = StatusStarting
	case r == nil || !r.tracked():
		keep = false
	default:
		if now := s.refreshLocked(ctx, botID); now == nil {
			next = r.status()
		} else if now.tracked() {
			next = now.status()
		} else {
			keep = false
		}
	}
	if !keep {
		s.unwatch(botID, gen)
		return false
	}
	if next == StatusRunning || next == StatusFailed {
		*wait = s.runningPoll
	} else {
		*wait = s.poll
	}
	return true
}

func (s *Service) Ticket(ctx context.Context, botID string, h http.Header, host string) (map[string]any, error) {
	notRunning := func() error { return conflictErr("preview_not_running", map[string]any{"bot_id": botID}) }
	if s.d.SnapshotOnly {
		return nil, notRunning()
	}
	r, err := loadRow(ctx, s.d.Store, botID)
	if err != nil {
		return nil, upErr(err)
	}
	if r == nil || r.Status != "running" || r.Host == db.LocalHost {
		return nil, notRunning()
	}
	t, ok := s.d.Proxy.Tunnel(botID)
	if !ok {
		return nil, notRunning()
	}
	origin, ok := UIOrigin(h, host)
	if !ok {
		return nil, badErr("無法從 Origin／Host 判斷管理頁的網址")
	}
	cfg := s.d.Settings.Preview(ctx)
	base, ok := cfg.Base()
	if !ok {
		if strings.HasPrefix(origin, "https://") {
			return nil, conflictErr("preview_public_url_required", map[string]any{"bot_id": botID, "proxy_port": cfg.Port()})
		}
		base = fmt.Sprintf("http://%s:%d", OriginHost(origin), cfg.Port())
	}
	secure := strings.HasPrefix(base, "https://")
	tok := s.d.Proxy.issue(botID, t.ID, origin, secure)
	return map[string]any{"url": base + EnterPath + "?t=" + tok, "expires_in": int64(TicketTTL / time.Second), "single_preview": true}, nil
}

func (s *Service) FilePage(ctx context.Context, botID, name string, h http.Header, host string) (map[string]any, error) {
	if s.d.SnapshotOnly {
		return nil, conflictErr("preview_not_running", map[string]any{"bot_id": botID})
	}
	if err := s.d.Proxy.ProbeFile(ctx, botID, name); err != nil {
		return nil, err
	}
	origin, ok := UIOrigin(h, host)
	if !ok {
		return nil, badErr("無法從 Origin／Host 判斷管理頁的網址")
	}
	cfg := s.d.Settings.Preview(ctx)
	base, ok := cfg.Base()
	if !ok {
		if strings.HasPrefix(origin, "https://") {
			return nil, conflictErr("preview_public_url_required", map[string]any{"bot_id": botID, "proxy_port": cfg.Port()})
		}
		base = fmt.Sprintf("http://%s:%d", OriginHost(origin), cfg.Port())
	}
	tok, ok := s.d.Proxy.IssueFileTicket(botID, name)
	if !ok {
		return nil, conflictErr("preview_not_running", map[string]any{"bot_id": botID})
	}
	return map[string]any{"url": base + EnterPath + "?t=" + tok, "expires_in": int64(TicketTTL / time.Second)}, nil
}
