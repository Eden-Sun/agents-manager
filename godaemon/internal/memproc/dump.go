package memproc

import (
	"bytes"
	"encoding/base64"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	markerEnv      = "---AM-ENV---"
	markerLinuxEnv = "---AM-LINUX-ENV---"
	markerStart    = "---AM-START---"
)

type procEnv struct {
	values map[string]string
	blob   string
	text   bool
}

var nulEnvKeys = map[string]bool{
	"AM_BOT_ID":         true,
	"AM_PROJECT_ID":     true,
	"HERDR_PANE_ID":     true,
	"HERDR_SOCKET_PATH": true,
	"HERDR_SESSION":     true,
}

func envValue(env procEnv, key string) string {
	if !env.text {
		return env.values[key]
	}
	want := key + "="
	for _, t := range strings.Fields(env.blob) {
		if v, ok := strings.CutPrefix(t, want); ok {
			return v
		}
	}
	return ""
}

func parseLinuxEnviron(encoded string) (procEnv, bool) {
	if encoded == "" {
		return procEnv{}, false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(raw) == 0 || raw[len(raw)-1] != 0 {
		return procEnv{}, false
	}
	values := map[string]string{}
	entries := raw[:len(raw)-1]
	if len(entries) > 0 {
		for _, entry := range bytes.Split(entries, []byte{0}) {
			if len(entry) == 0 {
				return procEnv{}, false
			}
			sep := bytes.IndexByte(entry, '=')
			if sep <= 0 {
				return procEnv{}, false
			}
			key := string(entry[:sep])
			if !nulEnvKeys[key] {
				continue
			}
			value := entry[sep+1:]
			if !utf8.Valid(value) {
				return procEnv{}, false
			}
			if _, dup := values[key]; dup {
				return procEnv{}, false
			}
			values[key] = string(value)
		}
	}
	return procEnv{values: values}, true
}

func parseLinuxEnv(section string) map[int32]procEnv {
	m := map[int32]procEnv{}
	seen := map[int32]bool{}
	for _, line := range lines(section) {
		pid, rest, ok := splitPidLine(line)
		if !ok {
			continue
		}
		if seen[pid] {
			delete(m, pid)
			continue
		}
		seen[pid] = true
		encoded, ok := strings.CutPrefix(strings.TrimLeftFunc(rest, unicode.IsSpace), "NUL:")
		if !ok {
			continue
		}
		if env, ok := parseLinuxEnviron(encoded); ok {
			m[pid] = env
		}
	}
	return m
}

func parseEnv(section string) map[int32]procEnv {
	first, rest, _ := strings.Cut(section, "\n")
	if strings.TrimSuffix(first, "\r") == markerLinuxEnv {
		return parseLinuxEnv(rest)
	}
	m := map[int32]procEnv{}
	for _, line := range lines(section) {
		pid, rest, ok := splitPidLine(line)
		if !ok {
			continue
		}
		m[pid] = procEnv{blob: rest, text: true}
	}
	return m
}

func splitPidLine(line string) (int32, string, bool) {
	line = strings.TrimLeftFunc(line, unicode.IsSpace)
	i := strings.IndexFunc(line, unicode.IsSpace)
	if i < 0 {
		return 0, "", false
	}
	pid, err := parseI32(line[:i])
	if err != nil {
		return 0, "", false
	}
	_, size := utf8.DecodeRuneInString(line[i:])
	return pid, line[i+size:], true
}

func splitAt(out, marker string) (string, string) {
	at := 0
	for at < len(out) {
		next := len(out)
		line := out[at:]
		if nl := strings.IndexByte(line, '\n'); nl >= 0 {
			line = line[:nl]
			next = at + nl + 1
		}
		if strings.TrimRight(line, "\r") == marker {
			return out[:at], out[next:]
		}
		at = next
	}
	return out, ""
}

func splitSections(out string) (string, string) {
	head, env := splitAt(out, markerEnv)
	tree, _ := splitAt(head, markerStart)
	return tree, env
}

func startSection(out string) string {
	head, _ := splitAt(out, markerEnv)
	_, start := splitAt(head, markerStart)
	return start
}

func parseStart(section string) map[int32]string {
	m := map[int32]string{}
	for _, line := range lines(section) {
		line = strings.TrimSpace(line)
		pidText, rest, ok := cutAtSpace(line)
		if !ok {
			continue
		}
		pid, err := parseI32(pidText)
		if err != nil {
			continue
		}
		started := strings.Join(strings.Fields(rest), " ")
		if started != "" {
			m[pid] = started
		}
	}
	return m
}

func cutAtSpace(s string) (string, string, bool) {
	i := strings.IndexFunc(s, unicode.IsSpace)
	if i < 0 {
		return "", "", false
	}
	_, size := utf8.DecodeRuneInString(s[i:])
	return s[:i], s[i+size:], true
}

func lines(s string) []string {
	out := strings.Split(s, "\n")
	if len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	for i := range out {
		out[i] = strings.TrimSuffix(out[i], "\r")
	}
	return out
}

func parseI32(s string) (int32, error) {
	v, err := strconv.ParseInt(s, 10, 32)
	return int32(v), err
}
