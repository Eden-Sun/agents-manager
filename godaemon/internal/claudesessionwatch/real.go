package claudesessionwatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type Real struct {
	Exec             func(ctx context.Context, host, script string) (string, error)
	ClaudeIdentities func(ctx context.Context, host string) []string
	ConfigDir        func(ctx context.Context, host, identity string) (string, error)
}

func (r Real) ConfigDirs(ctx context.Context, host string) []ConfigDir {
	names := append([]string{""}, r.ClaudeIdentities(ctx, host)...)
	var out []ConfigDir
next:
	for _, name := range names {
		dir, err := r.ConfigDir(ctx, host, name)
		if err != nil {
			continue
		}
		for i := range out {
			if out[i].Dir == dir {
				out[i].Identities = append(out[i].Identities, name)
				continue next
			}
		}
		out = append(out, ConfigDir{Identities: []string{name}, Dir: dir})
	}
	return out
}

func readScript(dir string) string {
	d := herdr.ShQuote(strings.TrimRight(dir, "/"))
	return fmt.Sprintf("if [ ! -d %[1]s ]; then echo AM_NODIR; elif [ -f %[1]s/settings.json ]; then echo AM_FOUND; cat %[1]s/settings.json; else echo AM_NONE; fi", d)
}

func installScript(dir string) string {
	d := herdr.ShQuote(strings.TrimRight(dir, "/"))
	inner := "d=" + d + "; [ -d \"$d\" ] || { echo 'config 目錄不存在'; exit 3; }\n" +
		"[ ! -f \"$d/settings.json\" ] || [ -e \"$d/settings.json.am-bak-herdr\" ] || cp -p \"$d/settings.json\" \"$d/settings.json.am-bak-herdr\" || { echo '備份 settings.json 失敗，未安裝'; exit 4; }\n" +
		"CLAUDE_CONFIG_DIR=\"$d\" \"$p\" integration install claude 2>&1"
	return tools.LoginAbsSh("herdr") + "\n[ -n \"$p\" ] || { echo 'AM_NO_HERDR'; exit 0; }\n" + inner + "\n"
}

func takeRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

func (r Real) ReadSettings(ctx context.Context, host, dir string) (*string, error) {
	out, err := r.Exec(ctx, host, readScript(dir))
	if err != nil {
		return nil, err
	}
	if head, body, ok := strings.Cut(out, "\n"); ok && head == "AM_FOUND" {
		return &body, nil
	}
	if strings.TrimSpace(out) == "AM_NONE" {
		return nil, nil
	}
	if strings.TrimSpace(out) == "AM_NODIR" {
		return nil, errors.New("目錄不存在")
	}
	return nil, fmt.Errorf("讀 settings.json 的輸出不認得：%s", takeRunes(out, 80))
}

func (r Real) Install(ctx context.Context, host, dir string) error {
	out, err := r.Exec(ctx, host, installScript(dir))
	if err != nil {
		return err
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) == "AM_NO_HERDR" {
			return errors.New("這台找不到 herdr")
		}
	}
	if strings.Contains(out, "備份 settings.json 失敗") || strings.Contains(out, "config 目錄不存在") {
		return errors.New(takeRunes(strings.TrimSpace(out), 300))
	}
	return nil
}

type Watcher struct {
	Store    *db.CoreStore
	Probe    Probe
	Attempts *Attempts
	Hosts    func(ctx context.Context) []Host
	Now      func() time.Time
	first    time.Duration
	every    time.Duration
}

func NewWatcher(store *db.CoreStore, probe Probe, hosts func(ctx context.Context) []Host, now func() time.Time) (*Watcher, error) {
	if store == nil || probe == nil || hosts == nil || now == nil {
		return nil, errors.New("claude session watch: every dependency is required")
	}
	return &Watcher{Store: store, Probe: probe, Attempts: &Attempts{}, Hosts: hosts, Now: now, first: FirstSweep, every: Sweep}, nil
}

func Cutoff(now time.Time) string {
	return now.UTC().Add(-NoSessionAfter).Format("2006-01-02T15:04:05.000Z")
}

func (w *Watcher) Round(ctx context.Context) {
	SweepOnce(ctx, w.Store, w.Probe, w.Attempts, w.Hosts(ctx), Cutoff(w.Now()))
}

func (w *Watcher) Run(ctx context.Context) {
	wait := w.first
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		w.Round(ctx)
		wait = w.every
	}
}
