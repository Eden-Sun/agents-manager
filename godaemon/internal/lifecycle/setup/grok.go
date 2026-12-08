package setup

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	GrokHooksFile       = "agents-manager.json"
	GrokDispatchSH      = "grok-hook.sh"
	codexHookSH         = "codex-hook.sh"
	remoteKillGuardSH   = "kill-guard.sh"
	remoteGrokReadLimit = 262_144
)

func RemoteHookSH(root string) string {
	return strings.ReplaceAll(remoteHookTemplate, "__AM_REMOTE_ROOT__", root)
}

func GrokHooksFileFor(instance string) string {
	if instance != "" {
		return "agents-manager-" + instance + ".json"
	}
	return GrokHooksFile
}

func instanceGate(instance string) string {
	if instance != "" {
		return "[ \"${AM_INSTANCE:-}\" = " + hosts.SHQuote(instance) + " ] || exit 0\n"
	}
	return "[ -z \"${AM_INSTANCE:-}\" ] || exit 0\n"
}

func RemoteGrokDispatchSH(root, instance string) string {
	return "#!/bin/sh\n# agents-manager grok dispatcher (SPEC §12). Installed by the daemon; no-op outside daemon panes.\n# 子 agent 的 pane 繼承母 bot 的身份，這裡就不送（#1031，同 hook.sh）。\n[ -z \"${AM_CHILD_OF:-}\" ] || exit 0\n[ -n \"$AM_BOT_ID\" ] && [ -n \"$AM_HOOK_TOKEN\" ] || exit 0\n" +
		instanceGate(instance) +
		"H=\"$HOME/" + root + "/bots/$AM_BOT_ID/hook.sh\"\n[ -x \"$H\" ] || exit 0\nexec \"$H\" grok \"$AM_BOT_ID\" " + RemoteTokenSlot + "\n"
}

func LocalGrokDispatchSH(exe, dataDir, instance string) string {
	return "#!/bin/sh\n# agents-manager grok dispatcher (SPEC §12). Rewritten by the daemon on every grok bot start; no-op outside daemon panes.\n[ -n \"$AM_BOT_ID\" ] && [ -n \"$AM_HOOK_TOKEN\" ] || exit 0\n" +
		instanceGate(instance) +
		"exec " + hosts.SHQuote(exe) + " hook grok --bot \"$AM_BOT_ID\" --port \"${AM_PORT:-7788}\" --data-dir " + hosts.SHQuote(dataDir) + "\n"
}

func GrokHome(env map[string]string, home string) string {
	path := strings.TrimSpace(env["GROK_HOME"])
	if path == "" {
		return home + "/.grok"
	}
	trimmed := strings.TrimRight(path, "/")
	if trimmed == "" && strings.HasPrefix(path, "/") {
		return "/"
	}
	return trimmed
}

const remoteGrokReadBody = `am_bad() { printf 'AM_GROK_UNTRUSTED\n'; exit 0; }
[ -L "$G" ] && am_bad
if [ ! -e "$F" ] && [ ! -L "$F" ]; then printf 'AM_GROK_MISSING\n'; exit 0; fi
[ ! -L "$F" ] && [ -f "$F" ] || am_bad
{
  exec 3< "$F" || am_bad
  if stat -c %Y "$F" >/dev/null 2>&1; then
    a=$(stat -L -c '%d %i %h %s' "$F") || am_bad
    b=$(stat -L -c '%d %i %h %s' /dev/fd/3) || am_bad
  else
    a=$(stat -L -f '%d %i %l %z' "$F") || am_bad
    # macOS 的 /dev/fd/3 是 devfs 節點，%d 回的是 devfs 而不是檔案所在的磁碟，跟 "$F" 永遠對不上；
    # BSD stat 不帶路徑時讀 stdin 的 fd，就是開著的那個檔。
    b=$(stat -L -f '%d %i %l %z' <&3) || am_bad
  fi
  [ "$a" = "$b" ] || am_bad
  set -- $b
  [ "$3" = 1 ] && [ "$4" -le 262144 ] || am_bad
  [ ! -L "$G" ] && [ ! -L "$F" ] || am_bad
  printf 'AM_GROK_FILE\n'
  head -c 262145 <&3 | base64
} 2>/dev/null
`

func remoteGrokReadScript(hooksDir, file string) string {
	return "G=" + hosts.SHQuote(hooksDir) + "\nF=\"$G\"/" + hosts.SHQuote(file) + "\n" + remoteGrokReadBody
}

type remoteFile struct{ text, hash string }

func parseRemoteGrokFile(out string) (*remoteFile, error) {
	head, body, _ := strings.Cut(out, "\n")
	if head == "AM_GROK_MISSING" {
		return nil, nil
	}
	if head != "AM_GROK_FILE" {
		return nil, errors.New("remote grok hooks file is not a safe regular file: " + strings.TrimSpace(out))
	}
	encoded := strings.Map(func(r rune) rune {
		if strings.ContainsRune(" \t\n\r\f", r) {
			return -1
		}
		return r
	}, body)
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	if len(data) > remoteGrokReadLimit {
		return nil, errors.New("remote grok hooks file is too large")
	}
	if !utf8.Valid(data) {
		return nil, errors.New("invalid utf-8 in remote grok hooks file")
	}
	sum := sha256.Sum256(data)
	return &remoteFile{text: string(data), hash: hex.EncodeToString(sum[:])}, nil
}

func remoteGrokExpectScript(file string, expected *string) string {
	f := "F=" + hosts.SHQuote(file) + "\n"
	if expected == nil {
		return f + "[ ! -e \"$F\" ] && [ ! -L \"$F\" ] || { printf 'AM_GROK_CHANGED\\n'; exit 0; }\n"
	}
	return f + "[ ! -L \"$F\" ] && [ -f \"$F\" ] || { printf 'AM_GROK_CHANGED\\n'; exit 0; }\nif command -v sha256sum >/dev/null 2>&1; then NOW=$(sha256sum \"$F\" | awk '{print $1}'); else NOW=$(shasum -a 256 \"$F\" | awk '{print $1}'); fi\n[ \"$NOW\" = " +
		hosts.SHQuote(*expected) + " ] || { printf 'AM_GROK_CHANGED\\n'; exit 0; }\n"
}

func (d Deps) installRemoteGrokHook(ctx context.Context, h Host, env map[string]string) (bool, error) {
	home, err := d.Hosts.Home(ctx, h.Fence)
	if err != nil {
		return false, err
	}
	root := d.remoteRoot()
	dispatcher := home + "/" + root + "/" + GrokDispatchSH
	hooksDir := GrokHome(env, home) + "/hooks"
	file := GrokHooksFileFor(d.Instance)
	read, err := d.sshExec(ctx, h, remoteGrokReadScript(hooksDir, file))
	if err != nil {
		return false, err
	}
	existing, err := parseRemoteGrokFile(read)
	if err != nil {
		return false, err
	}
	var text, expected *string
	if existing != nil {
		text, expected = &existing.text, &existing.hash
	}
	merged := d.Hooks.MergeRemoteGrok(text, dispatcher, RemoteKillGuardCmd(home+"/"+root+"/"+remoteKillGuardSH, "grok"))
	same := existing != nil && trimEnd(existing.text) == trimEnd(merged)
	publish := `ln "$T" "$F" && rm -f "$T" || { printf 'AM_GROK_CHANGED\n'; exit 0; }`
	if same {
		publish = `rm -f "$T"`
	} else if expected != nil {
		publish = `mv -f "$T" "$F"`
	}
	guard := remoteGrokExpectScript(file, expected)
	script := "set -e\numask 077\nW=" + hosts.SHQuote(dispatcher) +
		"\nmkdir -p \"$(dirname \"$W\")\"\nWT=$(mktemp \"$W.tmp.XXXXXX\")\ncat > \"$WT\" <<'AM_WRAP_EOF'\n" + RemoteGrokDispatchSH(root, d.Instance) +
		"AM_WRAP_EOF\nchmod 700 \"$WT\"\nmv -f \"$WT\" \"$W\"\nG=" + hosts.SHQuote(hooksDir) +
		"\nmkdir -p \"$G\"\n[ ! -L \"$G\" ] && [ -d \"$G\" ] || { printf 'AM_GROK_UNTRUSTED\\n'; exit 0; }\nchmod 700 \"$G\"\ncd \"$G\"\nF=" + hosts.SHQuote(file) +
		"\n" + guard + "\nT=$(mktemp .agents-manager.XXXXXX)\ntrap 'rm -f \"$T\"' EXIT HUP INT TERM\ncat > \"$T\" <<'AM_JSON_EOF'\n" + merged +
		"\nAM_JSON_EOF\nchmod 600 \"$T\"\n" + guard + "\n" + publish + "\nprintf 'AM_GROK_INSTALLED\\n'\n"
	out, err := d.sshExec(ctx, h, script)
	if err != nil {
		return false, err
	}
	if !strings.Contains(out, "AM_GROK_INSTALLED") {
		return false, errors.New("remote grok hook install did not confirm:\n" + strings.TrimSpace(out))
	}
	logger.Info("remote grok hook installed", "host", h.Name, "hooks_dir", hooksDir, "changed", !same)
	return !same, nil
}

func trimEnd(s string) string { return strings.TrimRightFunc(s, isRustSpace) }
