package hosts

import (
	"fmt"
	"strings"
	"unicode"
)

var sshOptKeys = map[string]bool{
	"connecttimeout": true, "connectionattempts": true, "stricthostkeychecking": true, "userknownhostsfile": true,
	"globalknownhostsfile": true, "identityfile": true, "identitiesonly": true, "serveraliveinterval": true,
	"serveralivecountmax": true, "hostkeyalgorithms": true, "pubkeyacceptedalgorithms": true,
	"pubkeyauthentication": true, "passwordauthentication": true, "kbdinteractiveauthentication": true,
	"compression": true, "addressfamily": true, "loglevel": true, "user": true, "hostkeyalias": true,
	"checkhostip": true, "updatehostkeys": true, "tcpkeepalive": true,
}

func SSHTargetProblem(ssh string) string {
	hostPart := ssh
	if i := strings.LastIndex(ssh, "@"); i >= 0 {
		hostPart = ssh[i+1:]
	}
	if ssh == "" || strings.HasPrefix(ssh, "-") || strings.HasPrefix(hostPart, "-") || strings.ContainsFunc(ssh, isSpaceOrControl) {
		return "ssh target must be a host (or user@host / ssh_config alias): no leading `-`, whitespace or control characters"
	}
	return ""
}

func isSpaceOrControl(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r)
}

func SSHOptsProblem(opts []string) string {
	clean := func(v string) bool {
		return v != "" && !strings.HasPrefix(v, "-") && !strings.ContainsFunc(v, unicode.IsControl)
	}
	for i := 0; i < len(opts); i++ {
		a := opts[i]
		switch {
		case a == "-4" || a == "-6" || a == "-q":
		case a == "-i":
			i++
			if i >= len(opts) || !clean(opts[i]) {
				return "ssh_opts: `-i` needs a key file path (not starting with `-`)"
			}
		case a == "-o":
			i++
			if i >= len(opts) {
				return "ssh_opts: `-o` needs a Key=Value"
			}
			if why := sshOptionProblem(opts[i]); why != "" {
				return "ssh_opts: " + why
			}
		case strings.HasPrefix(a, "-o") && len(a) > 2:
			if why := sshOptionProblem(a[2:]); why != "" {
				return "ssh_opts: " + why
			}
		default:
			return fmt.Sprintf("ssh_opts: `%s` is not an allowed ssh option (allowed: -i <file>, -o <Key>=<Value>, -4, -6, -q)", truncate40(a))
		}
	}
	return ""
}

func sshOptionProblem(kv string) string {
	if strings.ContainsFunc(kv, func(r rune) bool {
		return unicode.IsControl(r) || (unicode.IsSpace(r) && r != ' ')
	}) {
		return "an -o value contains a control character, newline or non-ASCII whitespace"
	}
	key, value := kv, ""
	if i := strings.IndexFunc(kv, func(r rune) bool { return r == '=' || unicode.IsSpace(r) }); i >= 0 {
		key = kv[:i]
		value = strings.TrimSpace(kv[i+1:])
	}
	if !sshOptKeys[asciiLower(key)] {
		return fmt.Sprintf("`-o %s` is not an allowed ssh option key (it could run a command or open a tunnel)", truncate40(key))
	}
	if value == "" || strings.HasPrefix(value, "-") {
		return fmt.Sprintf("`-o %s` needs a value that does not start with `-`", key)
	}
	return ""
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func truncate40(s string) string {
	r := []rune(s)
	if len(r) > 40 {
		return string(r[:40])
	}
	return s
}
