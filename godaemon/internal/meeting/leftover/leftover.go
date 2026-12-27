package leftover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	Label = "am-meeting-guest"

	recordFile   = "meeting-guest.json"
	folderName   = "meeting-guest"
	briefingFile = "briefing.txt"
	within       = 20 * time.Second
)

type Host interface {
	Known(host string) (connected, configured bool)
	Exec(ctx context.Context, host, script string, stdin []byte) (code int, stdout string, err error)
	CloseGuestPane(ctx context.Context, host, workspace string) error
	SweepGuestPanes(ctx context.Context, host string) error
}

type Guest struct {
	Dir  string
	Host Host
}

type record struct {
	Host      string `json:"host"`
	Dir       string `json:"dir"`
	Workspace string `json:"workspace"`
	ConfigDir string `json:"config_dir"`
	Session   string `json:"session"`
}

var (
	folderPart  = regexp.MustCompile(`^g\.[A-Za-z0-9]{8}$`)
	sessionPart = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

func (g Guest) path() string { return filepath.Join(g.Dir, recordFile) }

func (g Guest) forget() {
	if err := os.Remove(g.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("meeting: the record of an old guest could not be removed", "error", err)
	}
}

func (g Guest) Remove(ctx context.Context) {
	raw, err := os.ReadFile(g.path())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var r record
	if err == nil {
		err = json.Unmarshal(raw, &r)
	}
	if err != nil || r.Host == "" {
		slog.Warn("meeting: the record of an old guest is unreadable", "error", err)
		g.forget()
		return
	}
	up, configured := g.Host.Known(r.Host)
	if !configured {
		g.forget()
		return
	}
	if !up {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	if err := g.clear(ctx, r); err != nil {
		slog.Warn("meeting: a guest of the previous version is still there; removed later", "host", r.Host, "error", err)
		return
	}
	slog.Info("meeting: a guest of the previous version was removed", "host", r.Host)
	g.forget()
}

func (g Guest) clear(ctx context.Context, r record) error {
	if r.Workspace != "" {
		if err := g.Host.CloseGuestPane(ctx, r.Host, r.Workspace); err != nil {
			return err
		}
	}
	if err := g.Host.SweepGuestPanes(ctx, r.Host); err != nil {
		return err
	}
	code, out, err := g.Host.Exec(ctx, r.Host, r.script(), nil)
	if err == nil && code != 0 {
		err = fmt.Errorf("the clean-up ended with %d: %s", code, strings.TrimSpace(out))
	}
	return err
}

func (r record) script() string {
	script := "set -u\nleft=0\ngone() { if [ -e \"$1\" ] || [ -L \"$1\" ]; then left=1; fi; }\n"
	if path.IsAbs(r.Dir) && path.Clean(r.Dir) == r.Dir && folderPart.MatchString(path.Base(r.Dir)) && path.Base(path.Dir(r.Dir)) == folderName {
		note := path.Join(path.Dir(r.Dir), "empty", briefingFile)
		for _, p := range []string{r.Dir, note} {
			script += "rm -rf " + hosts.SHQuote(p) + "\ngone " + hosts.SHQuote(p) + "\n"
		}
	}
	if sessionPart.MatchString(r.Session) {
		config := `"$HOME/.claude"`
		if r.ConfigDir != "" {
			config = hosts.SHQuote(r.ConfigDir)
		}
		script += "c=" + config + "\ns=" + r.Session + "\n" +
			"i=0\nwhile ps -axo command= | grep -v grep | grep -q -- \"--session-id $s\"; do [ $i -lt 25 ] || exit 1; sleep 0.2; i=$((i+1)); done\n" +
			"for f in \"$c\"/projects/*/\"$s\".jsonl; do if [ -f \"$f\" ]; then rm -f \"$f\"; gone \"$f\"; fi; done\n"
	}
	return script + "exit $left\n"
}
