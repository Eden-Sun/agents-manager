package setup

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	GuardSigFile    = "guard.sig"
	unknownGuardSig = "unknown"
)

type GuardBot struct {
	Bot   db.Bot
	RunID string
	Env   map[string]string
}

type GuardPending struct {
	BotID   string
	BotName string
	Kind    string
	RunID   string
}

type GuardFailure struct{ Bot, Error string }

type GuardRefresh struct {
	GuardUpdated   bool
	ConfigsUpdated []string
	Pending        []GuardPending
	Failed         []GuardFailure
}

func RemoteClaudePreToolUse(p RemoteHookPaths, bot db.Bot, timeZone string) any {
	return hooksOf(remoteClaudeSettings(p, bot, timeZone, false))["PreToolUse"]
}

func BotEnv(bot db.Bot) map[string]string { return botEnv(bot) }

func GuardSignatureOf(preToolUse any) (string, error) {
	raw, err := serdejson.MarshalSortedString(preToolUse)
	if err != nil {
		return "", err
	}
	return baseline.ShortHash([]byte(raw)), nil
}

func killGuardInstallScript(path, guard string) string {
	sum := sha256.Sum256([]byte(guard))
	return "KG=" + hosts.SHQuote(path) + "\nR=$(dirname \"$KG\")\n[ -d \"$R\" ] || { printf 'AM_KG_NOROOT\\n'; exit 0; }\n" +
		"if [ -f \"$KG\" ] && [ ! -L \"$KG\" ]; then\n" +
		"if command -v sha256sum >/dev/null 2>&1; then NOW=$(sha256sum \"$KG\" | awk '{print $1}'); else NOW=$(shasum -a 256 \"$KG\" | awk '{print $1}'); fi\n" +
		"if [ \"$NOW\" = " + hosts.SHQuote(hex.EncodeToString(sum[:])) + " ]; then chmod 700 \"$KG\"; printf 'AM_KG_SAME\\n'; exit 0; fi\n" +
		"fi\n" +
		"set -e\numask 077\nKT=$(mktemp \"$KG.tmp.XXXXXX\")\ncat > \"$KT\" <<'AM_KILL_GUARD_EOF'\n" + guard + "AM_KILL_GUARD_EOF\nchmod 700 \"$KT\"\nmv -f \"$KT\" \"$KG\"\nprintf 'AM_KG_UPDATED\\n'\n"
}

func guardReadScript(dir string) string {
	return "D=" + hosts.SHQuote(dir) + "\n[ -d \"$D\" ] || { printf 'AM_NO_DIR\\n'; exit 0; }\n" +
		"printf 'AM_SIG:%s\\n' \"$(cat \"$D/" + GuardSigFile + "\" 2>/dev/null)\"\n" +
		"if [ -f \"$D/claude-settings.json\" ] && [ ! -L \"$D/claude-settings.json\" ]; then printf 'AM_SETTINGS\\n'; base64 < \"$D/claude-settings.json\"; fi\n"
}

func GuardWriteScript(dir string, settings, sig *string) string {
	s := "set -e\numask 077\nD=" + hosts.SHQuote(dir) + "\n[ -d \"$D\" ]\n"
	if settings != nil {
		s += "T=$(mktemp \"$D/.claude-settings.XXXXXX\")\ncat > \"$T\" <<'AM_SETTINGS_EOF'\n" + *settings + "AM_SETTINGS_EOF\nchmod 600 \"$T\"\nmv -f \"$T\" \"$D/claude-settings.json\"\n"
	}
	if sig != nil {
		s += "T=$(mktemp \"$D/.guard-sig.XXXXXX\")\nprintf '%s' " + hosts.SHQuote(*sig) + " > \"$T\"\nchmod 600 \"$T\"\nmv -f \"$T\" \"$D/" + GuardSigFile + "\"\n"
	}
	return s + "printf 'AM_GUARD_WRITTEN\\n'\n"
}

type guardFiles struct{ sig, settings *string }

func parseGuardRead(out string) (*guardFiles, error) {
	var sig *string
	for line := range strings.Lines(out) {
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if strings.TrimSpace(line) == "AM_NO_DIR" {
			return nil, nil
		}
		if v, ok := strings.CutPrefix(line, "AM_SIG:"); ok && sig == nil {
			v = strings.TrimSpace(v)
			sig = &v
		}
	}
	if sig == nil {
		return nil, errors.New("remote guard read did not confirm:\n" + strings.TrimSpace(out))
	}
	files := &guardFiles{}
	if *sig != "" {
		files.sig = sig
	}
	if _, body, ok := strings.Cut(out, "AM_SETTINGS\n"); ok {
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
		if !utf8.Valid(data) {
			return nil, errors.New("invalid utf-8 in the remote claude settings")
		}
		text := string(data)
		files.settings = &text
	}
	return files, nil
}

func settingsHooks(text *string) (map[string]any, bool) {
	if text == nil {
		return nil, false
	}
	v, err := serdejson.DecodeAny(*text)
	if err != nil {
		return nil, false
	}
	root, _ := v.(map[string]any)
	hooks, _ := root["hooks"].(map[string]any)
	return hooks, true
}

func interruptForRefresh(known *bool, existing *string) bool {
	if known != nil {
		return *known
	}
	hooks, _ := settingsHooks(existing)
	_, ok := hooks["Interrupt"]
	return ok
}

func (d Deps) RefreshRemoteGuards(ctx context.Context, h Host, timeZone string, bots []GuardBot, interrupt *bool) (GuardRefresh, error) {
	var r GuardRefresh
	home, err := d.Hosts.Home(ctx, h.Fence)
	if err != nil {
		return r, err
	}
	out, err := d.sshExec(ctx, h, killGuardInstallScript(home+"/"+d.remoteRoot()+"/"+remoteKillGuardSH, d.Guard.Script()))
	if err != nil {
		return r, err
	}
	if strings.Contains(out, "AM_KG_UPDATED") {
		r.GuardUpdated = true
	} else if !strings.Contains(out, "AM_KG_SAME") && !strings.Contains(out, "AM_KG_NOROOT") {
		return r, errors.New("remote kill-guard install did not confirm:\n" + strings.TrimSpace(out))
	}
	for _, b := range bots {
		changed, pending, err := d.refreshGuardBot(ctx, h, timeZone, b, interrupt)
		if err != nil {
			r.Failed = append(r.Failed, GuardFailure{Bot: b.Bot.Name, Error: err.Error()})
			continue
		}
		if changed {
			r.ConfigsUpdated = append(r.ConfigsUpdated, b.Bot.Name)
		}
		if pending {
			r.Pending = append(r.Pending, GuardPending{BotID: b.Bot.ID, BotName: b.Bot.Name, Kind: b.Bot.Kind, RunID: b.RunID})
		}
	}
	return r, nil
}

func (d Deps) refreshGuardBot(ctx context.Context, h Host, timeZone string, b GuardBot, interrupt *bool) (changed, pending bool, err error) {
	p, err := d.remoteBotDir(ctx, h, b.Bot.ID)
	if err != nil {
		return false, false, err
	}
	_, want, ok := d.Guard.Signature(b.Bot, p, timeZone)
	if !ok {
		return false, false, nil
	}
	out, err := d.sshExec(ctx, h, guardReadScript(p.Dir))
	if err != nil {
		return false, false, err
	}
	files, err := parseGuardRead(out)
	if err != nil || files == nil {
		return false, false, err
	}
	baseline := want
	switch b.Bot.Kind {
	case "claude", kinds.MuseClaude:
		if changed, baseline, err = d.refreshClaudeSettings(ctx, h, p, b.Bot, timeZone, files.settings, interrupt); err != nil {
			return false, false, err
		}
	case "grok":
		if changed, err = d.installRemoteGrokHook(ctx, h, b.Env); err != nil {
			return false, false, err
		}
		if changed {
			baseline = unknownGuardSig
		}
	case "agy":
		var home *string
		if v, ok := b.Env["HOME"]; ok {
			home = &v
		}
		if changed, err = d.Hooks.InstallRemoteAgy(ctx, h.Fence, home); err != nil {
			return false, false, err
		}
		if changed {
			baseline = unknownGuardSig
		}
	default:
		return false, false, nil
	}
	if files.sig != nil {
		return changed, *files.sig != want, nil
	}
	out, err = d.sshExec(ctx, h, GuardWriteScript(p.Dir, nil, &baseline))
	if err != nil {
		return false, false, err
	}
	if !strings.Contains(out, "AM_GUARD_WRITTEN") {
		return false, false, errors.New("remote guard signature write did not confirm:\n" + strings.TrimSpace(out))
	}
	return changed, baseline != want, nil
}

func (d Deps) refreshClaudeSettings(ctx context.Context, h Host, p RemoteHookPaths, bot db.Bot, timeZone string, existing *string, interrupt *bool) (changed bool, loaded string, err error) {
	data, err := prettyJSON(remoteClaudeSettings(p, bot, timeZone, interruptForRefresh(interrupt, existing)))
	if err != nil {
		return false, "", err
	}
	text := string(data) + "\n"
	changed = existing == nil || *existing != text
	if changed {
		out, err := d.sshExec(ctx, h, GuardWriteScript(p.Dir, &text, nil))
		if err != nil {
			return false, "", err
		}
		if !strings.Contains(out, "AM_GUARD_WRITTEN") {
			return false, "", errors.New("remote claude settings write did not confirm:\n" + strings.TrimSpace(out))
		}
	}
	hooks, ok := settingsHooks(existing)
	if !ok {
		return changed, unknownGuardSig, nil
	}
	loaded, err = GuardSignatureOf(hooks["PreToolUse"])
	return changed, loaded, err
}
