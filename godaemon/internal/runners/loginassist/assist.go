package loginassist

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

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	msgInProgress  = "這個身份已有登入程序；先完成或關閉原登入終端再重試"
	msgBadCode     = "code 只能有英數字與 _ . ~ # : / + = % -，最長 1024 字"
	msgDeviceFlow  = "這個身份用裝置碼登入：到登入網站輸入畫面上的碼就好，不需要貼回終端"
	msgAlreadySent = "這個登入終端已送過 code；請等結果，或關閉終端後重新登入"
	msgNotAwaiting = "登入終端現在不在等 code（%s），一個字都沒送；到「終端」看一下或重新按登入"
	whyPromptMoved = "提示已經不在畫面最後一行"
	whyNoPrompt    = "畫面上還沒有等 code 的提示"
	whyNotRunning  = "%s 已經不在這個終端裡跑了"
	whyExited      = "送出前 %s 已經結束；code 沒有送出，請重新登入"
	readSource     = "recent_unwrapped"
)

var ErrNotReady = errors.New("loginassist: dependencies are not wired")

type Shells interface {
	Read(ctx context.Context, host, paneID, source string, lines uint32, ansi bool) (map[string]any, error)
	SendText(ctx context.Context, host, paneID, text string, enter bool) error
	SendKeys(ctx context.Context, host, paneID string, keys []string) error
	IsLive(host, paneID, createdAt string) bool
}

type Hosts interface {
	Fence(ctx context.Context, host string) (ports.HostFence, ports.SessionID, bool)
}

type Herdr interface {
	PaneProcessInfo(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) ([]ports.HerdrProcessInfo, error)
}

type Outcome interface {
	LoginFinished(ctx context.Context, host, identity string)
}

type Deps struct {
	Shells  Shells
	Hosts   Hosts
	Herdr   Herdr
	Outcome Outcome
	Now     func() time.Time
	Sleep   func(ctx context.Context, d time.Duration) bool

	afterTyped func(paneID string)
}

type key struct{ host, id string }

type entry struct {
	identity       string
	kind           string
	shellCreatedAt string
	opened         time.Time
	codeSent       bool
	menuPicks      uint8
	quitSent       bool
}

type Assist struct {
	deps Deps

	mu           sync.Mutex
	panes        map[key]*entry
	reservations map[key]bool
}

func New(deps Deps) (*Assist, error) {
	if deps.Shells == nil || deps.Hosts == nil || deps.Herdr == nil || deps.Outcome == nil {
		return nil, ErrNotReady
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Sleep == nil {
		deps.Sleep = func(ctx context.Context, d time.Duration) bool {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return false
			case <-t.C:
				return true
			}
		}
	}
	return &Assist{deps: deps, panes: map[key]*entry{}, reservations: map[key]bool{}}, nil
}

func notFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func (a *Assist) fresh(e *entry) bool {
	return e != nil && a.deps.Now().Sub(e.opened) < MaxAge
}

type Reservation struct {
	a      *Assist
	key    key
	active bool
}

func inProgress(host, identity string, paneID, kind *string) *ports.LcError {
	body := map[string]any{"host": host, "identity": identity, "message": msgInProgress}
	if paneID != nil {
		body["pane_id"] = *paneID
		body["kind"] = *kind
	}
	return ports.NewLcConflict("identity_login_in_progress", body)
}

func (a *Assist) Reserve(host, identity string) (*Reservation, error) {
	k := key{host, identity}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reservations[k] {
		return nil, inProgress(host, identity, nil, nil)
	}
	for pk, e := range a.panes {
		if pk.host == host && e.identity == identity && a.fresh(e) {
			pane, kind := pk.id, e.kind
			return nil, inProgress(host, identity, &pane, &kind)
		}
	}
	a.reservations[k] = true
	return &Reservation{a: a, key: k, active: true}, nil
}

func (r *Reservation) Register(paneID, shellCreatedAt, kind string) {
	a := r.a
	a.mu.Lock()
	defer a.mu.Unlock()
	a.panes[key{r.key.host, paneID}] = &entry{identity: r.key.id, kind: kind, shellCreatedAt: shellCreatedAt, opened: a.deps.Now()}
	delete(a.reservations, r.key)
	r.active = false
}

func (r *Reservation) Release() {
	a := r.a
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.active {
		delete(a.reservations, r.key)
		r.active = false
	}
}

func (a *Assist) Forget(host, paneID string) {
	a.mu.Lock()
	delete(a.panes, key{host, paneID})
	a.mu.Unlock()
}

func (a *Assist) ForgetHost(host string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.reservations {
		if k.host == host {
			delete(a.reservations, k)
		}
	}
	for k := range a.panes {
		if k.host == host {
			delete(a.panes, k)
		}
	}
}

func (a *Assist) IsRegistered(host, paneID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.fresh(a.panes[key{host, paneID}])
}

func (a *Assist) PruneDead(host, identity string) {
	type cand struct{ pane, created string }
	var cands []cand
	a.mu.Lock()
	for k, e := range a.panes {
		if k.host == host && e.identity == identity && a.fresh(e) {
			cands = append(cands, cand{k.id, e.shellCreatedAt})
		}
	}
	a.mu.Unlock()
	for _, c := range cands {
		if !a.deps.Shells.IsLive(host, c.pane, c.created) {
			a.Forget(host, c.pane)
		}
	}
}

func (a *Assist) readText(ctx context.Context, host, paneID string) (string, error) {
	v, err := a.deps.Shells.Read(ctx, host, paneID, readSource, ReadLines, false)
	if err != nil {
		return "", err
	}
	text, _ := v["text"].(string)
	return text, nil
}

func parseFor(kind, text string) Screen {
	switch kind {
	case "codex":
		return ParseDeviceScreen(text)
	case "agy":
		return ParseAgyScreen(text)
	case muse.Kind:
		return Screen(muse.ParseLoginScreen(text))
	}
	return ParseScreen(text)
}

func (a *Assist) readScreen(ctx context.Context, host, paneID, kind string) (Screen, error) {
	text, err := a.readText(ctx, host, paneID)
	if err != nil {
		return Screen{}, err
	}
	return parseFor(kind, text), nil
}

type pid struct {
	known bool
	n     int64
}

func pidOf(p *int64) pid {
	if p == nil {
		return pid{}
	}
	return pid{known: true, n: *p}
}

func (a *Assist) foregroundPIDs(ctx context.Context, host, paneID, cli string) ([]pid, error) {
	fence, session, ok := a.deps.Hosts.Fence(ctx, host)
	if !ok {
		return nil, notFound("host")
	}
	procs, err := a.deps.Herdr.PaneProcessInfo(ctx, fence, session, paneID)
	if err != nil {
		return nil, nil
	}
	var out []pid
	for _, p := range procs {
		argv := p.Argv
		if p.Argv0 != nil {
			argv = append(slices.Clip(argv), *p.Argv0)
		}
		if slices.ContainsFunc(argv, func(arg string) bool { return filepath.Base(arg) == cli }) {
			out = append(out, pidOf(p.PID))
		}
	}
	return out, nil
}

func (a *Assist) AgyAssistTick(ctx context.Context, host, paneID string, loggedIn bool) {
	k := key{host, paneID}
	a.mu.Lock()
	e := a.panes[k]
	if e == nil || e.kind != "agy" || !a.fresh(e) {
		a.mu.Unlock()
		return
	}
	picks, quitSent := e.menuPicks, e.quitSent
	a.mu.Unlock()
	text, err := a.readText(ctx, host, paneID)
	if err != nil {
		return
	}
	if onGoogle, isMenu := AgyMenuCursor(text); isMenu {
		if loggedIn || picks >= AgyMaxMenuPicks {
			return
		}
		a.mu.Lock()
		if e := a.panes[k]; e != nil {
			e.menuPicks++
		}
		a.mu.Unlock()
		keys := []string{"up", "enter"}
		if onGoogle {
			keys = []string{"enter"}
		}
		if err := a.deps.Shells.SendKeys(ctx, host, paneID, keys); err != nil {
			slog.Warn("could not pick the agy login method", "host", host, "pane_id", paneID, "error", err)
		}
		return
	}
	if !loggedIn || quitSent {
		return
	}
	screen := ParseAgyScreen(text)
	if screen.AwaitingCode || screen.Failure != nil || strings.Contains(text, agyBackHint) {
		return
	}
	if pids, err := a.foregroundPIDs(ctx, host, paneID, "agy"); err != nil || len(pids) == 0 {
		return
	}
	a.mu.Lock()
	if e := a.panes[k]; e != nil {
		e.quitSent = true
	}
	a.mu.Unlock()
	if a.deps.Shells.SendText(ctx, host, paneID, "/quit", false) == nil {
		_ = a.deps.Shells.SendKeys(ctx, host, paneID, []string{"enter"})
	}
}

type target struct {
	identity string
	kind     string
	codeSent bool
}

func (a *Assist) target(host, paneID string) (target, error) {
	a.mu.Lock()
	e := a.panes[key{host, paneID}]
	if !a.fresh(e) {
		a.mu.Unlock()
		return target{}, notFound("login pane")
	}
	t, created := target{identity: e.identity, kind: e.kind, codeSent: e.codeSent}, e.shellCreatedAt
	a.mu.Unlock()
	if !a.deps.Shells.IsLive(host, paneID, created) {
		a.Forget(host, paneID)
		return target{}, notFound("login pane")
	}
	return t, nil
}

func opt(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func (a *Assist) Status(ctx context.Context, host, paneID string) (map[string]any, error) {
	t, err := a.target(host, paneID)
	if err != nil {
		return nil, err
	}
	screen, err := a.readScreen(ctx, host, paneID, t.kind)
	if err != nil {
		return nil, err
	}
	flow := "code"
	if IsDeviceFlow(t.kind) {
		flow = "device"
	}
	return map[string]any{
		"host": host, "pane_id": paneID, "identity": t.identity, "kind": t.kind, "flow": flow,
		"url": opt(screen.URL), "device_code": opt(screen.DeviceCode), "awaiting_code": screen.AwaitingCode,
		"code_sent": t.codeSent, "failure": opt(screen.Failure),
	}, nil
}

func notAwaiting(why string) *ports.LcError {
	return ports.NewLcConflict("not_awaiting_code", map[string]any{"sent": false, "message": fmt.Sprintf(msgNotAwaiting, why), "retryable": true})
}

func codeAlreadySent() *ports.LcError {
	return ports.NewLcConflict("code_already_sent", map[string]any{"sent": false, "message": msgAlreadySent})
}

func (a *Assist) claimCodeSend(host, paneID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.panes[key{host, paneID}]
	if !a.fresh(e) {
		return notFound("login pane")
	}
	if e.codeSent {
		return codeAlreadySent()
	}
	e.codeSent = true
	return nil
}

func (a *Assist) releaseCodeSend(host, paneID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.panes[key{host, paneID}]; e != nil {
		e.codeSent = false
	}
}

func (a *Assist) finished(ctx context.Context, host, identity string) map[string]any {
	a.deps.Outcome.LoginFinished(ctx, host, identity)
	return map[string]any{"sent": true, "outcome": "finished", "message": nil}
}

func (a *Assist) SubmitCode(ctx context.Context, host, paneID, code string) (map[string]any, error) {
	code = strings.TrimSpace(code)
	if !ValidCode(code) {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: msgBadCode}
	}
	t, err := a.target(host, paneID)
	if err != nil {
		return nil, err
	}
	if IsDeviceFlow(t.kind) {
		return nil, ports.NewLcConflict("login_code_not_used", map[string]any{"sent": false, "message": msgDeviceFlow})
	}
	if t.codeSent {
		return nil, codeAlreadySent()
	}
	screen, err := a.readScreen(ctx, host, paneID, t.kind)
	if err != nil {
		return nil, err
	}
	if !screen.AwaitingCode {
		if screen.URL != nil {
			return nil, notAwaiting(whyPromptMoved)
		}
		return nil, notAwaiting(whyNoPrompt)
	}
	before, err := a.foregroundPIDs(ctx, host, paneID, t.kind)
	if err != nil {
		return nil, err
	}
	if len(before) == 0 {
		return nil, notAwaiting(fmt.Sprintf(whyNotRunning, t.kind))
	}
	if err := a.claimCodeSend(host, paneID); err != nil {
		return nil, err
	}
	if err := a.deps.Shells.SendText(ctx, host, paneID, code, false); err != nil {
		a.releaseCodeSend(host, paneID)
		return nil, err
	}
	if a.deps.afterTyped != nil {
		a.deps.afterTyped(paneID)
	}
	if !a.stillThere(ctx, host, paneID, t.kind, before) {
		if err := a.deps.Shells.SendKeys(ctx, host, paneID, []string{"ctrl+u"}); err != nil {
			slog.Warn("could not clear the login code typed into the shell", "host", host, "pane_id", paneID, "error", err)
		}
		return nil, notAwaiting(fmt.Sprintf(whyExited, t.kind))
	}
	if err := a.deps.Shells.SendKeys(ctx, host, paneID, []string{"enter"}); err != nil {
		return nil, err
	}
	slog.Info("a login code was typed into the login pane", "host", host, "pane_id", paneID, "identity", t.identity)
	deadline := a.deps.Now().Add(OutcomeWait)
	for {
		if !a.deps.Sleep(ctx, OutcomePoll) {
			return nil, &ports.LcError{Kind: ports.LcUpstream, Message: ctx.Err().Error(), Cause: ctx.Err()}
		}
		s, err := a.readScreen(ctx, host, paneID, t.kind)
		switch {
		case err != nil:
			return a.finished(ctx, host, t.identity), nil
		case s.Failure != nil:
			return map[string]any{"sent": true, "outcome": "failed", "message": *s.Failure}, nil
		case !s.AwaitingCode:
			return a.finished(ctx, host, t.identity), nil
		}
		if !a.deps.Now().Before(deadline) {
			return map[string]any{"sent": true, "outcome": "pending", "message": nil}, nil
		}
	}
}

func (a *Assist) stillThere(ctx context.Context, host, paneID, cli string, before []pid) bool {
	now, err := a.foregroundPIDs(ctx, host, paneID, cli)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(now, func(p pid) bool { return slices.Contains(before, p) })
}
