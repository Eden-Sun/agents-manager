package configcheck

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	slugNameRE         = "[a-z][a-z0-9_-]{0,31}"
	idRE               = "[A-Za-z0-9_-]{1,64}"
	botNameRE          = "1–32 個字，不可含 @ , : ;，空白只能單一個、夾在中間"
	minLeaseTTLSecs    = 10
	maxLeaseTTLSecs    = 24 * 60 * 60
	maxEnvEntries      = 128
	maxEnvValueBytes   = 8 * 1024
	localHost          = "local"
	defaultProjectMode = "parent_child"
)

type Invalid struct{ Msg string }

func (e *Invalid) Error() string { return e.Msg + "（config.toml 未變更）" }

func IsInvalid(err error) bool {
	var inv *Invalid
	return errors.As(err, &inv)
}

func Validate(cfg config.Config) error {
	if msg := check(cfg); msg != "" {
		return &Invalid{Msg: msg}
	}
	return nil
}

func check(cfg config.Config) string {
	for _, p := range cfg.Projects {
		mode := p.ModeOrDefault()
		if mode != "parent_child" && mode != "expert" {
			return "invalid project mode"
		}
		managers := 0
		for _, b := range p.Bots {
			if b.Role != nil {
				switch *b.Role {
				case "manager", "executor", "advisor", "specialist", "scheduler":
				default:
					return "invalid bot role"
				}
				if *b.Role == "manager" {
					managers++
				}
			}
		}
		for _, b := range p.Bots {
			if b.Role != nil && *b.Role == "specialist" && (b.Track == nil || strings.TrimSpace(*b.Track) == "") {
				return "track_required"
			}
		}
		if mode == "expert" && managers != 1 {
			return "expert project requires exactly one manager"
		}
	}
	if t := cfg.Build.LeaseTTLSecs; t != nil && (*t < minLeaseTTLSecs || *t > maxLeaseTTLSecs) {
		return fmt.Sprintf("[build] lease_ttl_secs must be %d..=%d, got %d", minLeaseTTLSecs, maxLeaseTTLSecs, *t)
	}
	seenHosts := map[string]bool{}
	for _, h := range cfg.Hosts {
		if h.DaemonURL != nil && !validDaemonURL(*h.DaemonURL) {
			return "invalid host daemon_url"
		}
		if h.Name == localHost {
			return fmt.Sprintf("`%s` is reserved for this machine; remove the [[hosts]] entry named `%s`", localHost, localHost)
		}
		if !validSlugName(h.Name) {
			return fmt.Sprintf("invalid host name `%s` (must match %s)", h.Name, slugNameRE)
		}
		if strings.TrimSpace(h.SSH) == "" {
			return fmt.Sprintf("host `%s` has an empty ssh target", h.Name)
		}
		if strings.TrimSpace(h.HerdrSession) == "" {
			return fmt.Sprintf("host `%s` has an empty herdr_session", h.Name)
		}
		if why := hostTargetProblem(strings.TrimSpace(h.SSH), strings.TrimSpace(h.HerdrSession)); why != "" {
			return fmt.Sprintf("host `%s`: %s", h.Name, why)
		}
		if why := hosts.SSHOptsProblem(h.SSHOpts); why != "" {
			return fmt.Sprintf("host `%s`: %s", h.Name, why)
		}
		if h.SSHPort == 0 {
			return fmt.Sprintf("host `%s`: ssh_port must be 1..65535", h.Name)
		}
		if seenHosts[h.Name] {
			return fmt.Sprintf("duplicate [[hosts]] entry named `%s`", h.Name)
		}
		seenHosts[h.Name] = true
	}
	if p := cfg.Build.Remote.SSHPort; p != nil && *p == 0 {
		return "[build.remote] ssh_port must be 1..65535"
	}
	for _, i := range cfg.Identities {
		if !validSlugName(i.Name) {
			return fmt.Sprintf("invalid identity name `%s` (must match %s)", i.Name, slugNameRE)
		}
		if !validIdentityKind(i.Kind) {
			return fmt.Sprintf("invalid identity kind `%s` (must be %s)", i.Kind, kindsList())
		}
		if why := checkEnv(i.Env); why != "" {
			return fmt.Sprintf("identity `%s`: %s", i.Name, lcBad(why))
		}
		if why := checkArgs(i.Args); why != "" {
			return fmt.Sprintf("identity `%s`: %s", i.Name, lcBad(why))
		}
	}
	seenProjects := map[string]bool{}
	seenBots := map[string]bool{}
	for _, p := range cfg.Projects {
		if p.ID != nil {
			id := *p.ID
			if !ports.ValidID(id) {
				return fmt.Sprintf("invalid project id `%s` for project `%s` (must match %s)", id, p.Label, idRE)
			}
			if seenProjects[id] {
				return fmt.Sprintf("duplicate project id `%s` (project `%s`); remove the copied `id` line so a new one is generated", id, p.Label)
			}
			seenProjects[id] = true
		}
		if p.HandedOffTo != nil && strings.TrimSpace(*p.HandedOffTo) == "" {
			return fmt.Sprintf("project `%s` has an empty handed_off_to (remove the key to manage it here)", p.Label)
		}
		seenNames := map[string]bool{}
		for _, b := range p.Bots {
			if b.ID != nil {
				id := *b.ID
				if !ports.ValidID(id) {
					return fmt.Sprintf("invalid bot id `%s` for bot `%s` in project `%s` (must match %s)", id, b.Name, p.Label, idRE)
				}
				if seenBots[id] {
					return fmt.Sprintf("duplicate bot id `%s` (bot `%s` in project `%s`); remove the copied `id` line so a new one is generated", id, b.Name, p.Label)
				}
				seenBots[id] = true
			}
			if !lcaux.ValidBotName(b.Name) {
				return fmt.Sprintf("invalid bot name `%s` (%s)", b.Name, botNameRE)
			}
			if seenNames[b.Name] {
				return fmt.Sprintf("duplicate bot name `%s` in project `%s`", b.Name, p.Label)
			}
			seenNames[b.Name] = true
			if !validKind(b.Kind) && !kinds.IsAPI(b.Kind) {
				return fmt.Sprintf("invalid bot kind `%s` (must be %s)", b.Kind, botKindsList())
			}
			if why := checkEnv(b.Env); why != "" {
				return fmt.Sprintf("bot `%s`: %s", b.Name, lcBad(why))
			}
			if why := checkArgs(b.Args); why != "" {
				return fmt.Sprintf("bot `%s`: %s", b.Name, lcBad(why))
			}
			if b.Identity == nil || *b.Identity == "" {
				continue
			}
			idn := *b.Identity
			merged := tools.MergeIdentities(cfg.Identities, p.HostOrDefault(), nil, false)
			var found *tools.Identity
			for k := range merged {
				if merged[k].Identity.Name == idn {
					found = &merged[k].Identity
					break
				}
			}
			switch {
			case found == nil && contains(tools.ShellIdentityNames, idn):
			case found == nil && tools.IsBuiltinDefaultIdentity(b.Kind, idn):
			case found == nil:
				return fmt.Sprintf("bot `%s` references unknown identity `%s`", b.Name, idn)
			case found.Kind != b.Kind:
				return fmt.Sprintf("identity `%s` is for %s but bot `%s` is %s", idn, found.Kind, b.Name, b.Kind)
			}
		}
	}
	return ""
}

func validDaemonURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" || u.Hostname() == "" {
		return false
	}
	if u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return false
	}
	return u.Path == "" || u.Path == "/"
}

func hostTargetProblem(ssh, session string) string {
	if why := hosts.SSHTargetProblem(ssh); why != "" {
		return why
	}
	ok := len(session) > 0 && len(session) <= 64 && isASCIIAlnum(session[0])
	for i := 0; ok && i < len(session); i++ {
		c := session[i]
		ok = isASCIIAlnum(c) || c == '.' || c == '_' || c == '-'
	}
	if !ok {
		return "herdr_session must be 1-64 characters of [A-Za-z0-9._-], starting with a letter or digit"
	}
	return ""
}

func isASCIIAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func validSlugName(name string) bool {
	if name == "" || name[0] < 'a' || name[0] > 'z' || len(name) > 32 {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func validKind(kind string) bool { return contains(config.CLIKinds, kind) }

func validIdentityKind(kind string) bool { return contains(tools.Kinds, kind) }

func kindsList() string {
	k := tools.Kinds
	return strings.Join(k[:len(k)-1], ", ") + " or " + k[len(k)-1]
}

func botKindsList() string {
	return strings.Join(config.CLIKinds, ", ") + ", " + kinds.ClaudeAPI + ", " + kinds.OpenAIAPI
}

func checkEnv(env map[string]string) string {
	if len(env) > maxEnvEntries {
		return fmt.Sprintf("env has too many entries (max %d)", maxEnvEntries)
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := env[k]
		if !tools.ValidEnvName(k) {
			return fmt.Sprintf("env key `%s` is not a valid variable name ([A-Za-z_][A-Za-z0-9_]*)", firstRunes(k, 40))
		}
		if strings.HasPrefix(k, "AM_") {
			return fmt.Sprintf("env key `%s` is reserved (AM_* is set by the daemon)", k)
		}
		if len(v) > maxEnvValueBytes {
			return fmt.Sprintf("env `%s` value is too long (max %d bytes)", k, maxEnvValueBytes)
		}
		if strings.ContainsFunc(v, unicode.IsControl) {
			return fmt.Sprintf("env `%s` value must not contain control characters", k)
		}
	}
	return ""
}

func checkArgs(args []string) string {
	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return "args must not contain NUL"
		}
	}
	return ""
}

func firstRunes(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

func lcBad(msg string) string {
	var b strings.Builder
	b.WriteString(`Bad("`)
	for _, r := range msg {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case 0:
			b.WriteString(`\0`)
		default:
			if strconv.IsPrint(r) {
				b.WriteRune(r)
			} else {
				fmt.Fprintf(&b, `\u{%x}`, r)
			}
		}
	}
	b.WriteString(`")`)
	return b.String()
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
