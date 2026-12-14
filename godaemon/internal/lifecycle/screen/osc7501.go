package screen

import (
	"encoding/base64"
	"strconv"
	"strings"
)

type OSC7501Status struct {
	State       string
	App         string
	ID          string
	Kind        string
	Title       string
	Msg         string
	Progress    int
	HasProgress bool
}

func LatestOSC7501(text string) (OSC7501Status, bool) {
	var latest OSC7501Status
	found := false
	rest := text
	for {
		i := strings.Index(rest, "\x1b]7501;")
		if i < 0 {
			return latest, found
		}
		payload, tail, ok := cutOSC(rest[i+7:])
		if ok {
			if st, valid := parseOSC7501(payload); valid && (st.App == "" || st.App == "claude-code") {
				latest, found = st, true
			}
		}
		rest = tail
	}
}

func cutOSC(s string) (string, string, bool) {
	if i := strings.IndexByte(s, '\a'); i >= 0 {
		return s[:i], s[i+1:], true
	}
	if i := strings.Index(s, "\x1b\\"); i >= 0 {
		return s[:i], s[i+2:], true
	}
	return "", "", false
}

func parseOSC7501(payload string) (OSC7501Status, bool) {
	var st OSC7501Status
	if strings.HasPrefix(payload, "?") {
		return st, false
	}
	for _, field := range strings.Split(payload, ":") {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch key {
		case "state":
			st.State = value
		case "app":
			st.App = value
		case "id":
			st.ID = value
		case "kind":
			st.Kind = value
		case "title":
			st.Title = value
		case "msg":
			st.Msg = decodeOSC7501Msg(value)
		case "progress":
			if n, err := strconv.Atoi(value); err == nil {
				st.Progress, st.HasProgress = n, true
			}
		}
	}
	switch st.State {
	case "idle", "working", "done", "blocked", "clear":
		return st, true
	}
	return st, false
}

func decodeOSC7501Msg(value string) string {
	if decoded, err := base64.StdEncoding.DecodeString(value); err == nil {
		return string(decoded)
	}
	if decoded, err := base64.RawStdEncoding.DecodeString(value); err == nil {
		return string(decoded)
	}
	return value
}

func OSC7501Busy(text string) (bool, bool) {
	st, ok := LatestOSC7501(text)
	if !ok {
		return false, false
	}
	return st.State == "working" || st.State == "blocked", true
}

func OSC7501AwaitsInput(text string) (bool, bool) {
	st, ok := LatestOSC7501(text)
	if !ok {
		return false, false
	}
	return st.State == "idle" || st.State == "done", true
}
