package setup

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const hookRefreshBudget = 30 * time.Second

type HookRefresh struct {
	Updated     int
	OtherLayout []string
	Failed      []string
}

func hookRefreshScript(root, hook string) string {
	return "umask 077\nR=" + hosts.SHQuote(root) + "\n[ -d \"$R/bots\" ] || { printf 'AM_HOOKS_DONE 0\\n'; exit 0; }\n" +
		"N=$(mktemp \"$R/.hook-refresh.XXXXXX\") || exit 1\nT=\ntrap 'rm -f \"$N\" ${T:+\"$T\"}' EXIT\ntrap 'exit 1' HUP INT TERM\n" +
		"cat > \"$N\" <<'AM_HOOK_EOF' || exit 1\n" + hook + "AM_HOOK_EOF\n" +
		"am_layout() { sed -n '/^PROVIDER=/,/^DIR=/p' \"$1\"; }\n" +
		"am_replace() {\n" +
		"  T=$(mktemp \"$1.tmp.XXXXXX\") || return 1\n" +
		"  cp -p \"$1\" \"$T\" && cat \"$N\" > \"$T\" || return 1\n" +
		"  [ \"$(ls -i \"$1\")\" = \"$2\" ] || { rm -f \"$T\"; T=; return 0; }\n" +
		"  mv -f \"$T\" \"$1\" || return 1\n" +
		"  T=\n  C=$((C + 1))\n" +
		"}\n" +
		"C=0\nL=$(am_layout \"$N\")\n[ -n \"$L\" ] || exit 1\n" +
		"for H in \"$R\"/bots/*/hook.sh; do\n" +
		"  D=${H%/hook.sh}\n" +
		"  [ -f \"$H\" ] && [ ! -L \"$H\" ] && [ ! -L \"$D\" ] || continue\n" +
		"  I=$(ls -i \"$H\")\n" +
		"  cmp -s \"$N\" \"$H\" && continue\n" +
		"  if [ \"$(am_layout \"$H\")\" != \"$L\" ]; then printf 'AM_HOOK_LAYOUT %s\\n' \"${D##*/}\"; continue; fi\n" +
		"  am_replace \"$H\" \"$I\" || { [ -z \"$T\" ] || rm -f \"$T\"; T=; printf 'AM_HOOK_FAILED %s\\n' \"${D##*/}\"; }\n" +
		"done\nprintf 'AM_HOOKS_DONE %s\\n' \"$C\"\n"
}

func (d Deps) RefreshRemoteHooks(ctx context.Context, h Host) (HookRefresh, error) {
	var r HookRefresh
	ctx, cancel := context.WithTimeout(ctx, hookRefreshBudget)
	defer cancel()
	home, err := d.Hosts.Home(ctx, h.Fence)
	if err != nil {
		return r, err
	}
	root := d.remoteRoot()
	out, err := d.sshExec(ctx, h, hookRefreshScript(home+"/"+root, RemoteHookSH(root)))
	if err != nil {
		return r, err
	}
	done := false
	for line := range strings.Lines(out) {
		word, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch word {
		case "AM_HOOK_LAYOUT":
			r.OtherLayout = append(r.OtherLayout, rest)
		case "AM_HOOK_FAILED":
			r.Failed = append(r.Failed, rest)
		case "AM_HOOKS_DONE":
			r.Updated, err = strconv.Atoi(rest)
			done = err == nil
		}
	}
	if !done {
		return r, errors.New("remote hook refresh did not confirm:\n" + strings.TrimSpace(out))
	}
	return r, nil
}
