package agyinstall

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const InstallLock = "$HOME/.agents-manager-agy-install.lock"

const PlatformProbeSh = `s=$(uname -s 2>/dev/null); m=$(uname -m 2>/dev/null)
printf 'AM_UNAME %s %s\n' "$s" "$m"
musl=0
if [ "$s" = Linux ]; then
  if ldd --version 2>&1 | grep -qi musl || ls /lib/ld-musl-* >/dev/null 2>&1; then musl=1; fi
fi
printf 'AM_MUSL %s\n' "$musl"
`

const (
	installedMark = "AM_AGY_INSTALLED "
	installScript = `
BIN="$HOME/.local/bin"
mkdir -p "$BIN"
T=$(mktemp -d "${TMPDIR:-/tmp}/am-agy-install.XXXXXX") || exit 70
trap 'rm -rf "$T"; rm -f "$BIN/.agy.new.$$"' EXIT
HTTP_CODE=$(curl -fsSL --retry 2 --connect-timeout 20 -w '%{http_code}' -o "$T/agy.tgz" "$URL") || { echo "AM_AGY_DOWNLOAD_FAILED $URL" >&2; exit 71; }
case "$URL" in
  http://*|https://*)
    case "$HTTP_CODE" in 2??) ;; *) echo "AM_AGY_DOWNLOAD_FAILED $URL status=$HTTP_CODE" >&2; exit 71 ;; esac
    ;;
esac
[ -f "$T/agy.tgz" ] && [ ! -L "$T/agy.tgz" ] && [ -s "$T/agy.tgz" ] || { echo "AM_AGY_DOWNLOAD_FAILED $URL" >&2; exit 71; }
if command -v sha512sum >/dev/null 2>&1; then GOT=$(sha512sum "$T/agy.tgz" | cut -d' ' -f1)
elif command -v shasum >/dev/null 2>&1; then GOT=$(shasum -a 512 "$T/agy.tgz" | cut -d' ' -f1)
elif command -v openssl >/dev/null 2>&1; then GOT=$(openssl dgst -sha512 "$T/agy.tgz" | sed 's/^.*= //')
else echo "AM_AGY_NO_SHA512_TOOL" >&2; exit 72; fi
[ "$GOT" = "$SHA" ] || { echo "AM_AGY_SHA512_MISMATCH want=$SHA got=$GOT" >&2; exit 73; }
mkdir "$T/x"
tar -xzf "$T/agy.tgz" -C "$T/x" antigravity || { echo "AM_AGY_EXTRACT_FAILED" >&2; exit 74; }
[ -f "$T/x/antigravity" ] && [ ! -L "$T/x/antigravity" ] || { echo "AM_AGY_EXTRACT_FAILED not a regular file" >&2; exit 74; }
chmod 755 "$T/x/antigravity"
GOTV=$(AGY_CLI_DISABLE_AUTO_UPDATE=true "$T/x/antigravity" --version </dev/null 2>&1 | head -1 | tr -d '\r') || GOTV=""
case "$GOTV" in *"$WANT"*) ;; *) echo "AM_AGY_VERSION_MISMATCH want=$WANT got=$GOTV" >&2; exit 75;; esac
cp "$T/x/antigravity" "$BIN/.agy.new.$$"
chmod 755 "$BIN/.agy.new.$$"
mv -f "$BIN/.agy.new.$$" "$BIN/agy"
printf 'AM_AGY_INSTALLED %s %s\n' "$BIN/agy" "$GOTV"
`
)

func InstallBody(m Manifest) string {
	return "set -eu\nURL=" + hosts.SHQuote(m.URL) + "\nSHA=" + hosts.SHQuote(m.SHA512) + "\nWANT=" + hosts.SHQuote(m.Version) + installScript
}

func PlatformOf(probeOut string) (string, bool) {
	os, arch, seen, musl := "", "", false, false
	for _, line := range strings.Split(probeOut, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "AM_UNAME "); ok {
			f := strings.Fields(rest)
			if len(f) < 2 {
				return "", false
			}
			os, arch, seen = f[0], f[1], true
		} else if line == "AM_MUSL 1" {
			musl = true
		}
	}
	if !seen {
		return "", false
	}
	switch {
	case os == "Darwin" && arch == "arm64":
		return "darwin_arm64", true
	case os == "Darwin" && arch == "x86_64":
		return "darwin_amd64", true
	case os != "Linux":
		return "", false
	}
	platform := ""
	switch arch {
	case "x86_64", "amd64":
		platform = "linux_amd64"
	case "aarch64", "arm64":
		platform = "linux_arm64"
	default:
		return "", false
	}
	if musl {
		platform += "_musl"
	}
	return platform, true
}

func installedMarker(out string) (path, version string, ok bool) {
	for _, line := range strings.Split(out, "\n") {
		if rest, found := strings.CutPrefix(strings.TrimSpace(line), installedMark); found {
			path, version, _ = strings.Cut(rest, " ")
			return path, strings.TrimSpace(version), true
		}
	}
	return "", "", false
}
