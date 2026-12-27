package stop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const remoteMoveTimeout = 30 * time.Second

type RemoteHosts interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

func trashRootGuard(home, fallback string) string {
	return `H=` + hosts.SHQuote(home) + `
trash_untrusted() { ` + fallback + `; exit 0; }
case "$H" in /*) ;; *) trash_untrusted ;; esac
home_real=$(CDPATH= cd "$H" 2>/dev/null && pwd -P) || trash_untrusted
while [ "${home_real#//}" != "$home_real" ]; do home_real=${home_real#/}; done
[ -n "$home_real" ] && [ "$home_real" != "/" ] || trash_untrusted
case "$T" in "$H"/*) ;; *) trash_untrusted ;; esac
relative=${T#"$H"/}
current="$H"
while [ -n "$relative" ]; do
  component=${relative%%/*}
  case "$component" in ''|.|..) trash_untrusted ;; esac
  current="$current/$component"
  [ ! -L "$current" ] || trash_untrusted
  [ -e "$current" ] || mkdir "$current" || trash_untrusted
  case "$relative" in */*) relative=${relative#*/} ;; *) relative= ;; esac
done
if [ ! -d "$T" ]; then trash_untrusted; fi
trash_real=$(CDPATH= cd "$T" 2>/dev/null && pwd -P) || trash_untrusted
while [ "${trash_real#//}" != "$trash_real" ]; do trash_real=${trash_real#/}; done
expected="$home_real/${T#"$H"/}"
[ "$trash_real" = "$expected" ] || trash_untrusted
CDPATH= cd "$T" 2>/dev/null || trash_untrusted
T=.
`
}

func remoteMoveScript(home, root, bot, name string) string {
	return "set -e\nD=" + hosts.SHQuote(home+"/"+root+"/bots/"+bot) +
		"\nif [ ! -e \"$D\" ]; then\n  printf 'AM_NOTHING\\n'\n  exit 0\nfi\nT=" + hosts.SHQuote(home+"/"+root+"/bots-trash") +
		"\n" + trashRootGuard(home, "printf 'AM_UNTRUSTED\\n'") + "NAME=" + hosts.SHQuote(name) +
		"\nif [ -e \"$NAME\" ] || [ -L \"$NAME\" ]; then printf 'AM_UNTRUSTED\\n'; exit 0; fi\nmv \"$D\" \"$NAME\"\nprintf 'AM_TRASHED\\n'\n"
}

func (p *Purger) moveRemoteBotDir(ctx context.Context, fence ports.HostFence, bot ports.BotID) error {
	if !ports.ValidID(bot) {
		return fmt.Errorf("invalid bot id `%s`", bot)
	}
	ctx, cancel := context.WithTimeout(ctx, remoteMoveTimeout)
	defer cancel()
	home, err := p.Remote.Home(ctx, fence)
	if err != nil {
		return err
	}
	if home == "" {
		return errors.New("remote $HOME is empty")
	}
	name := fmt.Sprintf("%s.%d", bot, p.Clock.Now().UnixMilli())
	out, err := p.Exec.Exec(ctx, fence, remoteMoveScript(home, hosts.RemoteRootFor(p.Instance, p.Instance != ""), bot, name), nil)
	if err != nil {
		return err
	}
	if out.ExitCode == 0 && (strings.Contains(out.Stdout, "AM_TRASHED") || strings.Contains(out.Stdout, "AM_NOTHING")) {
		return nil
	}
	return fmt.Errorf("remote move to bots-trash did not confirm: %s", strings.TrimSpace(out.Stdout+out.Stderr))
}
