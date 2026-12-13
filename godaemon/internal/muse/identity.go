package muse

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	DataVar         = "XDG_DATA_HOME"
	NoAutoUpdateVar = "MUSE_NO_AUTO_UPDATE"

	LoginCommand     = "MUSE_NO_AUTO_UPDATE=1 muse login"
	LogoutCommand    = "MUSE_NO_AUTO_UPDATE=1 muse logout"
	VersionEnvPrefix = "MUSE_NO_AUTO_UPDATE=1"

	ChannelURL     = "https://api.meta.ai/muse-code/channels/muse-stable"
	InstallCommand = "MUSE_NO_AUTO_UPDATE=0 MUSE_SYNC_UPDATE=1 muse --version"
	InstallLock    = "$HOME/.agents-manager-muse-install.lock"
	InstallTimeout = 900 * time.Second

	deviceURLPrefix     = "https://auth.meta.com/oauth/device/"
	deviceURLMaxBytes   = 512
	authFailureMaxChars = 400
)

var (
	AccountKeys     = [...]string{ConfigHomeVar, DataVar}
	ForeignEnv      = [...]string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"}
	LoginStatusArgs = [...]string{"usage", "--json"}
)

const ShadowFnSH = `am_xdg_shadow() {
    [ -n "$1" ] && [ -n "$2" ] && [ "$1" != "$2" ] || return 0
    ( umask 077; mkdir -p "$1/$3" ) || return 1
    [ -d "$2" ] || return 0
    _sd=$(cd "$1" 2>/dev/null && pwd -P) || return 1
    [ "$_sd" != "$(cd "$2" 2>/dev/null && pwd -P)" ] || return 0
    for _sp in "$2"/.[!.]* "$2"/..?* "$2"/*; do
        [ -e "$_sp" ] || [ -L "$_sp" ] || continue
        _sn=${_sp##*/}
        [ "$_sn" != "$3" ] || continue
        if [ -d "$_sp" ] && [ "$(cd "$_sp" 2>/dev/null && pwd -P)" = "$_sd" ]; then continue; fi
        [ -e "$1/$_sn" ] || [ -L "$1/$_sn" ] || ln -sn "$_sp" "$1/$_sn" 2>/dev/null || [ -L "$1/$_sn" ] || return 1
    done
    return 0
}`

func LaunchArgs() []string {
	return []string{"-c", "context.foreign_personal_rules=false", "-c", "context.foreign_personal_skills=false"}
}

func IsolatePaneEnv[V any](env map[string]V) {
	for _, key := range ForeignEnv {
		delete(env, key)
	}
	env[NoAutoUpdateVar] = any("1").(V)
}

func PaneUnsetLine() string {
	return " unset " + strings.Join(ForeignEnv[:], " ") + "\n"
}

func ReadLoginAnswer(text string) (loggedIn, known bool) {
	if NotLoggedIn(text) {
		return false, true
	}
	i, j := strings.IndexByte(text, '{'), strings.LastIndexByte(text, '}')
	if i < 0 || j < i {
		return false, false
	}
	v, _ := decodeJSON(text[i : j+1])
	if reason, ok := strAt(v, "reason"); ok && reason == "api_key" {
		return true, true
	}
	allowance, _ := lookup(v, "allowance")
	_, ok := allowance.(map[string]any)
	return ok, ok
}

func IsAuthFailureLine(text string) bool {
	t := asciiLower(strings.TrimSpace(text))
	if t == "" || strings.Contains(t, "\n") || utf8.RuneCountInString(t) > authFailureMaxChars {
		return false
	}
	for _, p := range []string{"muse usage: ", "muse exec: ", "muse: ", "error: "} {
		if rest, ok := strings.CutPrefix(t, p); ok {
			t = rest
			break
		}
	}
	return (strings.HasPrefix(t, "not logged in") || strings.HasPrefix(t, "missing meta credentials")) && strings.Contains(t, "muse login")
}

type LoginScreen struct {
	URL          *string
	AwaitingCode bool
	Failure      *string
	DeviceCode   *string
}

func validDeviceCode(code string) bool {
	return len(code) >= 4 && len(code) <= 24 && allBytes(code, func(c byte) bool { return isASCIIAlnum(c) || c == '-' })
}

func deviceCodeOf(url string) (string, bool) {
	for _, kv := range strings.Split(strings.ReplaceAll(url, "?", "&"), "&")[1:] {
		if code, ok := strings.CutPrefix(kv, "code="); ok {
			return code, true
		}
	}
	return "", false
}

func isDeviceURL(url string) bool {
	return len(url) <= deviceURLMaxBytes && allBytes(url, func(c byte) bool {
		return isASCIIAlnum(c) || strings.IndexByte("-._~:/?&=%", c) >= 0
	})
}

func ParseLoginScreen(text string) LoginScreen {
	for _, line := range slices.Backward(strings.Split(text, "\n")) {
		at := strings.Index(line, deviceURLPrefix)
		if at < 0 {
			continue
		}
		url := strings.Fields(line[at:])[0]
		code, ok := deviceCodeOf(url)
		if ok && validDeviceCode(code) && isDeviceURL(url) {
			return LoginScreen{URL: &url, DeviceCode: &code}
		}
	}
	return LoginScreen{}
}

func isVersionPart(p string) bool {
	return p != "" && len(p) <= 9 && allBytes(p, isDigit)
}

func Latest(body string) (string, error) {
	v, err := serdejson.DecodeAny(body)
	if err != nil {
		return "", fmt.Errorf("讀 muse channel 回應失敗：%w", err)
	}
	raw, ok := strAt(v, "version")
	if !ok {
		return "", errors.New("muse channel 回應沒有 version")
	}
	core, ok := CoreVersion(raw)
	if !ok {
		return "", fmt.Errorf("muse channel 的 version 看不懂：「%s」", takeChars(raw, 60))
	}
	return core, nil
}

func CoreVersion(raw string) (string, bool) {
	core, _, _ := strings.Cut(raw, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 || slices.ContainsFunc(parts, func(p string) bool { return !isVersionPart(p) }) {
		return "", false
	}
	return core, true
}

func InstalledText(disk, running string) (string, bool) {
	d, dok := rstime.ParseVersion(disk)
	r, rok := rstime.ParseVersion(running)
	if !dok || !rok || slices.Compare(d, r) <= 0 {
		return "", false
	}
	return fmt.Sprintf("muse 有新版 %s（這個 run 跑的是 %s），已安裝，重啟套用", disk, running), true
}

type ShadowDir struct {
	Dir  string
	Real string
}

func ShadowDirs(env map[string]string, home string) []ShadowDir {
	dirs := []ShadowDir{}
	for _, v := range []struct{ name, real string }{{ConfigHomeVar, ".config"}, {DataVar, ".local/share"}} {
		value, ok := env[v.name]
		if !ok {
			continue
		}
		dir := config.ExpandHome(strings.TrimSpace(value), home)
		target := strings.TrimRight(home, "/") + "/" + v.real
		if strings.HasPrefix(dir, "/") && strings.TrimRight(dir, "/") != target {
			dirs = append(dirs, ShadowDir{Dir: dir, Real: target})
		}
	}
	return dirs
}

func ShadowSH(dirs []ShadowDir) string {
	var b strings.Builder
	b.WriteString(ShadowFnSH + "\n")
	for _, d := range dirs {
		fmt.Fprintf(&b, "am_xdg_shadow %s %s %s || exit 1\n", hosts.SHQuote(d.Dir), hosts.SHQuote(d.Real), Kind)
	}
	return b.String()
}
