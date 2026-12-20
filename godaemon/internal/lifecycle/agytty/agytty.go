package agytty

import (
	"context"
	"log/slog"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const ScriptTimeout = 5 * time.Second

type Outcome int

const (
	Restored Outcome = iota
	OK
	Skip
	Failed
)

func ParsePSLine(line string) (tty, args string, ok bool) {
	line = strings.TrimSpace(line)
	i := strings.IndexFunc(line, unicode.IsSpace)
	if i < 0 {
		return "", "", false
	}
	_, size := firstRune(line[i:])
	return line[:i], strings.TrimLeftFunc(line[i+size:], unicode.IsSpace), true
}

func firstRune(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return 0, 0
}

func ValidTTY(tty string) bool {
	if tty == "" || tty == "?" || tty == "??" {
		return false
	}
	for _, c := range tty {
		if !(c < 128 && (unicode.IsLetter(c) || unicode.IsDigit(c)) || c == '/' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func basename(s string) string {
	return s[strings.LastIndex(s, "/")+1:]
}

func ArgsAreAgy(args string) bool {
	f := strings.Fields(args)
	return len(f) > 0 && basename(f[0]) == "agy"
}

func AgyPID(procs []herdr.ProcessInfo) (int64, bool) {
	var found []herdr.ProcessInfo
	for _, p := range procs {
		var first *string
		if len(p.Argv) > 0 {
			first = &p.Argv[0]
		} else {
			first = p.Argv0
		}
		if first != nil && basename(*first) == "agy" {
			found = append(found, p)
		}
	}
	if len(found) != 1 || found[0].Pid == nil || *found[0].Pid <= 0 {
		return 0, false
	}
	return *found[0].Pid, true
}

const discoverScript = "ps -o tty=,args= -p @PID@ 2>/dev/null"

const restoreScript = `set -f
pid=@PID@
tty=@TTY@
case "$(uname -s)" in Darwin) f=-f ;; *) f=-F ;; esac
dev="/dev/$tty"
still_agy() {
  t=$(ps -o tty= -p "$pid" 2>/dev/null | tr -d ' ') || return 1
  a=$(ps -o args= -p "$pid" 2>/dev/null | sed 's/^ *//' | cut -d' ' -f1) || return 1
  [ "$t" = "$tty" ] || return 1
  [ -e "$dev" ] || return 1
  case "$a" in agy|*/agy) return 0 ;; esac
  return 1
}
still_agy || { echo skip; exit 0; }
s=$(stty $f "$dev" -a 2>/dev/null) || { echo skip; exit 0; }
on=no
for w in $s; do [ "$w" = echo ] && on=yes; done
[ "$on" = yes ] || { echo ok; exit 0; }
still_agy || { echo skip; exit 0; }
stty $f "$dev" -echo 2>/dev/null || { echo failed; exit 1; }
kill -WINCH "$pid" 2>/dev/null
echo restored
`

func DiscoverScript(pid int64) string {
	return strings.ReplaceAll(discoverScript, "@PID@", strconv.FormatInt(pid, 10))
}

func RestoreScript(pid int64, tty string) string {
	return strings.ReplaceAll(strings.ReplaceAll(restoreScript, "@PID@", strconv.FormatInt(pid, 10)), "@TTY@", herdr.ShQuote(tty))
}

type Processes interface {
	PaneProcessInfo(pane string) ([]herdr.ProcessInfo, error)
}

type Shell interface {
	Sh(ctx context.Context, host, script string, timeout time.Duration) (ports.ExecResult, error)
}

func RestoreEcho(ctx context.Context, sh Shell, host string, client Processes, pane string) Outcome {
	procs, err := client.PaneProcessInfo(pane)
	if err != nil {
		slog.Debug("agy echo: could not read the pane's foreground processes", "error", err)
		return Failed
	}
	if runtime.GOOS == "windows" && host == "local" {
		return Skip
	}
	pid, ok := AgyPID(procs)
	if !ok {
		return Skip
	}
	out, err := sh.Sh(ctx, host, DiscoverScript(pid), ScriptTimeout)
	if err != nil {
		slog.Debug("agy echo: ps lookup failed", "error", err)
		return Failed
	}
	if out.ExitCode != 0 {
		return Skip
	}
	tty, args, ok := ParsePSLine(strings.TrimSpace(out.Stdout))
	if !ok || !ValidTTY(tty) || !ArgsAreAgy(args) {
		return Skip
	}
	out, err = sh.Sh(ctx, host, RestoreScript(pid, tty), ScriptTimeout)
	if err != nil || out.ExitCode != 0 {
		slog.Debug("agy echo: restore script failed", "error", err, "code", out.ExitCode)
		return Failed
	}
	switch strings.TrimSpace(out.Stdout) {
	case "restored":
		return Restored
	case "ok":
		return OK
	}
	return Skip
}
