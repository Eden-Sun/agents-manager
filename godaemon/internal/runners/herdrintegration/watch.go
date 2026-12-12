package herdrintegration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	tailChars = 800

	reasonInstallInProgress = "install_in_progress"
)

type Ops interface {
	Status(ctx context.Context, host string) (string, error)
	Install(ctx context.Context, host, name string) (string, error)
}

type Host struct {
	Name      string
	Connected bool
}

type Login struct {
	Host string
	Tool string
}

type AutoOutcome struct {
	Host  string
	Name  string
	OK    bool
	State *string
	Error *string
	At    string
}

func (o AutoOutcome) json() map[string]any {
	return map[string]any{"ok": o.OK, "state": optional(o.State), "error": optional(o.Error), "at": o.At}
}

type hostSnap struct {
	checkedAt string
	err       *string
	items     []Row
}

type autoKey struct {
	host string
	name string
}

type Watch struct {
	mu         sync.Mutex
	hosts      map[string]*hostSnap
	installing map[string]bool
	auto       map[autoKey]AutoOutcome
}

func NewWatch() *Watch {
	return &Watch{hosts: map[string]*hostSnap{}, installing: map[string]bool{}, auto: map[autoKey]AutoOutcome{}}
}

func (w *Watch) record(host string, items []Row, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	snap, ok := w.hosts[host]
	if !ok {
		snap = &hostSnap{}
		w.hosts[host] = snap
	}
	snap.checkedAt = db.Now()
	if err != nil {
		text := err.Error()
		snap.err = &text
		return
	}
	snap.items, snap.err = items, nil
}

func (w *Watch) retain(hosts []Host) {
	w.mu.Lock()
	defer w.mu.Unlock()
	maps.DeleteFunc(w.hosts, func(name string, _ *hostSnap) bool {
		return !slices.ContainsFunc(hosts, func(h Host) bool { return h.Name == name })
	})
}

func (w *Watch) Snapshot() []any {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]any, 0, len(w.hosts))
	for _, host := range slices.Sorted(maps.Keys(w.hosts)) {
		snap := w.hosts[host]
		items := make([]any, 0, len(snap.items))
		for _, row := range snap.items {
			v := row.JSON()
			if o, ok := w.auto[autoKey{host, row.Name}]; ok {
				v["auto_install"] = o.json()
			}
			items = append(items, v)
		}
		out = append(out, map[string]any{"host": host, "checked_at": snap.checkedAt, "error": optional(snap.err), "items": items})
	}
	return out
}

func (w *Watch) read(host string) ([]Row, *string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	snap, ok := w.hosts[host]
	if !ok {
		return nil, nil
	}
	return slices.Clone(snap.items), snap.err
}

func (w *Watch) row(host, name string) *Row {
	items, _ := w.read(host)
	if i := slices.IndexFunc(items, func(r Row) bool { return r.Name == name }); i >= 0 {
		return &items[i]
	}
	return nil
}

func (w *Watch) RefreshHost(ctx context.Context, ops Ops, host string) {
	out, err := ops.Status(ctx, host)
	if err != nil {
		w.record(host, nil, err)
		return
	}
	w.record(host, ParseStatus(out), nil)
}

func (w *Watch) Sweep(ctx context.Context, ops Ops, hosts []Host) {
	w.retain(hosts)
	for _, h := range hosts {
		if h.Connected {
			w.RefreshHost(ctx, ops, h.Name)
		} else {
			w.record(h.Name, nil, errors.New("主機未連線"))
		}
	}
}

func tail(s string) string {
	t := []rune(strings.TrimSpace(s))
	if len(t) <= tailChars {
		return string(t)
	}
	return "…" + string(t[len(t)-tailChars:])
}

func (w *Watch) Install(ctx context.Context, ops Ops, host, name string, loggedIn map[Login]bool) (map[string]any, error) {
	if !slices.Contains(Tracked, name) {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: fmt.Sprintf("不支援的 integration：%s（只有 %s）", name, strings.Join(Tracked, "、"))}
	}
	state := ""
	if row := w.row(host, name); row != nil {
		state = row.State
	}
	switch state {
	case StateOutdated:
	case StateNotInstalled:
		i := slices.IndexFunc(AutoInstallTargets, func(t AutoTarget) bool { return t.Name == name })
		if i < 0 {
			return nil, ports.NewLcConflict("not_installed", map[string]any{"host": host, "name": name,
				"message": name + " 的 integration 還沒安裝；這裡只顯示（只有 grok／antigravity-cli 已登入時才能安裝）"})
		}
		if tool := AutoInstallTargets[i].Tool; !loggedIn[Login{host, tool}] {
			return nil, ports.NewLcConflict("not_installed", map[string]any{"host": host, "name": name, "logged_in": false,
				"message": fmt.Sprintf("%s 的 integration 還沒安裝，而且 %s 上的 %s 沒有登入（或探測問不到登入狀態）；登入之後才能裝", name, host, tool)})
		}
	case StateCurrent:
		return nil, ports.NewLcConflict("already_current", map[string]any{"host": host, "name": name,
			"message": name + " 的 integration 已是最新"})
	default:
		return nil, ports.NewLcConflict("state_unknown", map[string]any{"host": host, "name": name,
			"message": "還沒讀到這台的 integration 狀態，請稍後再試"})
	}
	return w.runInstall(ctx, ops, host, name)
}

func (w *Watch) claimInstall(host string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.installing[host] {
		return false
	}
	w.installing[host] = true
	return true
}

func (w *Watch) releaseInstall(host string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.installing, host)
}

func (w *Watch) installExclusively(ctx context.Context, ops Ops, host, name string) (string, error) {
	if !w.claimInstall(host) {
		return "", ports.NewLcConflict(reasonInstallInProgress, map[string]any{"host": host,
			"message": host + " 正在更新 integration，等它做完"})
	}
	defer w.releaseInstall(host)
	output, err := ops.Install(ctx, host, name)
	if err != nil {
		return "", &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf("在 %s 更新 %s integration 失敗：%s", host, name, tail(err.Error()))}
	}
	return output, nil
}

func (w *Watch) runInstall(ctx context.Context, ops Ops, host, name string) (map[string]any, error) {
	ctx = context.WithoutCancel(ctx)
	output, err := w.installExclusively(ctx, ops, host, name)
	if err != nil {
		return nil, err
	}
	w.RefreshHost(ctx, ops, host)
	if _, readErr := w.read(host); readErr != nil {
		return map[string]any{"host": host, "name": name, "state": nil, "integration": nil,
			"reread_error": *readErr, "output": tail(output)}, nil
	}
	out := map[string]any{"host": host, "name": name, "state": nil, "integration": nil, "output": tail(output)}
	if row := w.row(host, name); row != nil {
		out["state"] = row.State
		out["integration"] = row.JSON()
	}
	return out, nil
}

func (w *Watch) autoTried(key autoKey) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.auto[key]
	return ok
}

func (w *Watch) recordAuto(key autoKey, o AutoOutcome) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.auto[key] = o
}

func autoResult(out map[string]any, err error) (state, problem *string) {
	text := ""
	if err != nil {
		text = err.Error()
		return nil, &text
	}
	if s, ok := out["state"].(string); ok {
		if s == StateCurrent {
			return &s, nil
		}
		text = fmt.Sprintf("裝完狀態是 %s，不是最新", s)
		return &s, &text
	}
	text = "裝完讀不到這一家的狀態"
	if e, ok := out["reread_error"].(string); ok {
		text = "裝完重讀狀態失敗：" + e
	}
	return nil, &text
}

func (w *Watch) AutoInstall(ctx context.Context, ops Ops, hosts []Host, loggedIn map[Login]bool) []AutoOutcome {
	var done []AutoOutcome
	for _, h := range hosts {
		if !h.Connected {
			continue
		}
		if ctx.Err() != nil {
			return done
		}
		rows, readErr := w.read(h.Name)
		if readErr != nil {
			continue
		}
		for _, t := range AutoInstallTargets {
			missing := slices.ContainsFunc(rows, func(r Row) bool { return r.Name == t.Name && r.State == StateNotInstalled })
			key := autoKey{h.Name, t.Name}
			if !missing || !loggedIn[Login{h.Name, t.Tool}] || w.autoTried(key) {
				continue
			}
			if ctx.Err() != nil {
				return done
			}
			out, err := w.runInstall(ctx, ops, h.Name, t.Name)
			var lc *ports.LcError
			if errors.As(err, &lc) && lc.Kind == ports.LcConflict && lc.Body["reason"] == reasonInstallInProgress {
				continue
			}
			state, problem := autoResult(out, err)
			o := AutoOutcome{Host: h.Name, Name: t.Name, OK: problem == nil, State: state, Error: problem, At: db.Now()}
			if problem == nil {
				slog.Info("auto-installed the herdr integration (agent is logged in there)", "host", h.Name, "integration", t.Name)
			} else {
				slog.Warn("auto-install of the herdr integration failed; it is not retried until the daemon restarts", "host", h.Name, "integration", t.Name, "error", *problem)
			}
			w.recordAuto(key, o)
			done = append(done, o)
		}
	}
	return done
}
