package herdrupgrade

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const releaseBase = "https://github.com/herdrdev/herdr/releases/download"

const manualUpgradeCommand = `if command -v brew >/dev/null 2>&1 && brew list --versions herdr >/dev/null 2>&1; then if brew list --pinned 2>/dev/null | grep -qx herdr; then brew unpin herdr; brew upgrade herdr; brew pin herdr; else brew upgrade herdr; fi; if [ -f "$HOME/.local/bin/herdr" ] && [ ! -L "$HOME/.local/bin/herdr" ]; then curl -fsSL https://herdr.dev/install.sh | sh; fi; else curl -fsSL https://herdr.dev/install.sh | sh; fi`

const resolveScript = `perl -MCwd=abs_path -e 'my $a=abs_path($ARGV[0]); my $b=abs_path($ARGV[1]); die "cannot resolve service program\n" unless defined($a) && defined($b); die "service program differs from install binary\n" unless $a eq $b'`

const servicePrelude = "set -eu\nuid=$(id -u)\nexport XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$uid}\n"

const programLookupTemplate = `
case "$(uname -s)" in
Darwin)
  job=$(launchctl print "gui/$uid/"@label@)
  program=$(printf '%s\n' "$job" | sed -n 's/^[[:space:]]*program = //p' | sed 's/[[:space:]]*$//' | head -1)
  ;;
Linux)
  test "$(systemctl --user is-active @unit@)" = active
  job=$(systemctl --user show @unit@ --property=ExecStart --value)
  program=$(printf '%s\n' "$job" | sed -n 's/.*path=\([^;]*\);.*/\1/p' | sed 's/[[:space:]]*$//' | head -1)
  ;;
*) echo 'unsupported service platform' >&2; exit 1 ;;
esac
test -n "$program"
`

const programTemplate = `@prelude@@lookup@
case "$program" in /*) ;; *) echo "service program is not an absolute path: $program" >&2; exit 1 ;; esac
if test -L "$program" || ! test -f "$program"; then echo "server 跑的 $program is not a regular file (package manager install)" >&2; exit 1; fi
printf '%s' "$program"
`

const cliTemplate = `set -eu
hp=$( "${SHELL:-/bin/sh}" -lic "command -v herdr" 2>/dev/null | tail -1 )
case "$hp" in /*) ;; *) hp="" ;; esac
[ -n "$hp" ] || hp=$(command -v herdr 2>/dev/null || true)
case "$hp" in /*) ;; *) hp="" ;; esac
[ -n "$hp" ] || exit 0
a=$(perl -MCwd=abs_path -e 'print abs_path($ARGV[0])' "$hp")
b=$(perl -MCwd=abs_path -e 'print abs_path($ARGV[0])' @server@)
if test -n "$a" && test "$a" = "$b"; then exit 0; fi
if test -L "$hp" || ! test -f "$hp"; then echo "CLI／shim 解析到的 $hp is not a regular file (package manager install)" >&2; exit 1; fi
printf '%s' "$hp"
`

const restartTemplate = `
case "$(uname -s)" in
Darwin)
  plist=$(launchctl print "gui/$uid/"@label@ | sed -n 's/^[[:space:]]*path = //p' | sed 's/[[:space:]]*$//' | head -1)
  case "$plist" in *.plist) ;; *) plist="$HOME/Library/LaunchAgents/"@label@".plist" ;; esac
  test -f "$plist"
  launchctl bootout "gui/$uid/"@label@ || true
  n=0
  until launchctl bootstrap "gui/$uid" "$plist"; do
    n=$((n+1))
    test "$n" -lt 10
    sleep 1
  done
  ;;
Linux) systemctl --user restart @unit@ ;;
*) echo 'unsupported service platform' >&2; exit 1 ;;
esac
`

const swapTemplate = `set -eu
install=@install@
backup=@backup@
fresh=@fresh@
trap 'rm -f "$fresh"' EXIT
# Refuse a package-managed symlink even if it changed after preflight.
test -f "$install" && test ! -L "$install"
rm -f "$backup"
ln "$install" "$backup" 2>/dev/null || cp -p "$install" "$backup"
cp @staging@ "$fresh"
chmod 755 "$fresh"
mv -f "$fresh" "$install"
`

const rollbackTemplate = "set -eu\nfresh=@fresh@\ntrap 'rm -f \"$fresh\"' EXIT\ncp @backup@ \"$fresh\"\nchmod 755 \"$fresh\"\nmv -f \"$fresh\" @install@"

const versionTemplate = `set -u
attempt=0
while test "$attempt" -lt 20; do
  if out=$(@path@ --version 2>&1); then printf '%s' "$out"; exit 0; fi
  case "$out" in *'Text file busy'*|*'text file busy'*) attempt=$((attempt+1)); sleep 0.1 ;; *) printf '%s' "$out" >&2; exit 1 ;; esac
done
printf '%s' "$out" >&2; exit 1
`

func fill(template string, pairs ...string) string {
	return strings.NewReplacer(pairs...).Replace(template)
}

func sessionOK(s string) bool {
	if s == "" || strings.HasPrefix(s, ".") {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		alnum := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if !alnum && b != '-' && b != '_' && b != '.' {
			return false
		}
	}
	return true
}

func serviceNames(session string) (unit, label string, err error) {
	if !sessionOK(session) {
		return "", "", fmt.Errorf("session 名 `%s` 不能當 systemd/launchd 名稱", session)
	}
	return hosts.SHQuote("herdr@" + session + ".service"), hosts.SHQuote("dev.agents-manager.herdr-" + session), nil
}

func programLookup(label, unit string) string {
	return fill(programLookupTemplate, "@label@", label, "@unit@", unit)
}

func programScript(session string) (string, error) {
	unit, label, err := serviceNames(session)
	if err != nil {
		return "", err
	}
	return fill(programTemplate, "@prelude@", servicePrelude, "@lookup@", programLookup(label, unit)), nil
}

func cliScript(server string) string {
	return fill(cliTemplate, "@server@", hosts.SHQuote(server))
}

func preflightScript(session, install string) (string, error) {
	unit, label, err := serviceNames(session)
	if err != nil {
		return "", err
	}
	return servicePrelude + programLookup(label, unit) + resolveScript + " \"$program\" " + hosts.SHQuote(install) + "\n", nil
}

func restartScript(session string) (string, error) {
	unit, label, err := serviceNames(session)
	if err != nil {
		return "", err
	}
	return servicePrelude + fill(restartTemplate, "@label@", label, "@unit@", unit), nil
}

func sibling(file, name string) string {
	return path.Join(path.Dir(file), name)
}

func swapScript(staging, install, backup string) string {
	return fill(swapTemplate,
		"@install@", hosts.SHQuote(install),
		"@backup@", hosts.SHQuote(backup),
		"@fresh@", hosts.SHQuote(sibling(install, ".herdr.new-"+db.NewULID())),
		"@staging@", hosts.SHQuote(staging))
}

func rollbackScript(backup, install string) string {
	return fill(rollbackTemplate,
		"@fresh@", hosts.SHQuote(sibling(install, ".herdr.rollback-"+db.NewULID())),
		"@backup@", hosts.SHQuote(backup),
		"@install@", hosts.SHQuote(install))
}

func versionScript(file string) string {
	return fill(versionTemplate, "@path@", hosts.SHQuote(file))
}

func curlArgs(url, part string) []string {
	return []string{"-fsSL", "--proto", "=https", "--proto-redir", "=https", "--retry", "2", "--max-time", "300", "-o", part, url}
}

func downloadScript(version, asset, dest string) string {
	part := strings.TrimSuffix(dest, path.Ext(dest)) + ".part"
	args := curlArgs(releaseBase+"/v"+version+"/"+asset, part)
	for i, a := range args {
		args[i] = hosts.SHQuote(a)
	}
	return "set -eu\ncurl " + strings.Join(args, " ") + "\nchmod 755 " + hosts.SHQuote(part) + "\nmv -f " + hosts.SHQuote(part) + " " + hosts.SHQuote(dest)
}

func releaseInfoScript(version string) string {
	return "curl -fsSL --proto '=https' --proto-redir '=https' --max-time 30 -H 'Accept: application/vnd.github+json' " +
		hosts.SHQuote("https://api.github.com/repos/herdrdev/herdr/releases/tags/v"+version)
}

func digestScript(file string) string {
	q := hosts.SHQuote(file)
	return "set -eu\nif command -v sha256sum >/dev/null 2>&1; then sha256sum " + q + "; else shasum -a 256 " + q + "; fi"
}

func publishedDigest(body, asset string) (string, error) {
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		return "", fmt.Errorf("release API 回的不是 JSON：%w", err)
	}
	release, _ := v.(map[string]any)
	assets, _ := release["assets"].([]any)
	for _, a := range assets {
		entry, _ := a.(map[string]any)
		if name, ok := entry["name"].(string); !ok || name != asset {
			continue
		}
		digest, ok := entry["digest"].(string)
		if !ok {
			return "", fmt.Errorf("%s 沒有公布 digest", asset)
		}
		hex, ok := strings.CutPrefix(digest, "sha256:")
		if !ok || len(hex) != 64 || strings.Trim(hex, "0123456789abcdefABCDEF") != "" {
			return "", fmt.Errorf("%s 的 digest 不是 sha256：%s", asset, digest)
		}
		return strings.ToLower(hex), nil
	}
	return "", fmt.Errorf("release 裡沒有 %s", asset)
}

func assetFor(platform string) (string, error) {
	lines := strings.Split(strings.TrimSuffix(platform, "\n"), "\n")
	for len(lines) < 2 {
		lines = append(lines, "")
	}
	unsupported := errors.New("沒有對應的 release asset：" + platform)
	var osName, arch string
	switch strings.TrimSuffix(lines[0], "\r") {
	case "Darwin":
		osName = "macos"
	case "Linux":
		osName = "linux"
	default:
		return "", unsupported
	}
	switch strings.TrimSuffix(lines[1], "\r") {
	case "arm64", "aarch64":
		arch = "aarch64"
	case "x86_64":
		arch = "x86_64"
	default:
		return "", unsupported
	}
	return "herdr-" + osName + "-" + arch, nil
}
