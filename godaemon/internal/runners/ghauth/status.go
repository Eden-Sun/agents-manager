package ghauth

import (
	"maps"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Account struct {
	Login  string
	Active bool
	OK     bool
}

type Status struct {
	Installed   bool
	Path        *string
	LoginStatus *bool
	Accounts    []Account
}

func (s Status) LoggedIn() bool { return s.LoginStatus != nil && *s.LoginStatus }

func (s Status) StatusKnown() bool { return s.LoginStatus != nil }

func (s Status) Account() (string, bool) {
	for _, a := range s.Accounts {
		if a.Active {
			return a.Login, true
		}
	}
	if len(s.Accounts) > 0 {
		return s.Accounts[0].Login, true
	}
	return "", false
}

func (s Status) Switchable() (string, bool) {
	if s.LoggedIn() {
		return "", false
	}
	for _, a := range s.Accounts {
		if a.OK && !a.Active {
			return a.Login, true
		}
	}
	return "", false
}

func (s Status) toJSON(name string, mode, pending, errorText any) map[string]any {
	accounts := make([]any, 0, len(s.Accounts))
	for _, a := range s.Accounts {
		accounts = append(accounts, map[string]any{"login": a.Login, "active": a.Active, "ok": a.OK})
	}
	var account any
	if login, ok := s.Account(); ok {
		account = login
	}
	return map[string]any{
		"name":      name,
		"installed": s.Installed,
		"path":      s.Path,
		"logged_in": s.LoginStatus,
		"account":   account,
		"accounts":  accounts,
		"mode":      mode,
		"pending":   pending,
		"error":     errorText,
	}
}

func ParseProbe(out string) Status {
	var path, apiLogin *string
	var jsonBuf strings.Builder
	inJSON := false
	for _, line := range lines(out) {
		if rest, ok := strings.CutPrefix(line, "AM_PATH "); ok {
			if p := strings.TrimSpace(rest); p != "" {
				path = &p
			}
			continue
		}
		if strings.TrimSpace(line) == "AM_JSON_BEGIN" {
			inJSON = true
			jsonBuf.Reset()
			continue
		}
		if strings.TrimSpace(line) == "AM_JSON_END" {
			inJSON = false
			continue
		}
		if rest, ok := strings.CutPrefix(line, "AM_API_LOGIN "); ok {
			if login := strings.TrimSpace(rest); login != "" {
				apiLogin = &login
			}
		}
		if inJSON {
			jsonBuf.WriteString(line)
			jsonBuf.WriteByte('\n')
		}
	}
	st := Status{Installed: path != nil, Path: path}
	if accounts, ok := ParseAccounts(jsonBuf.String()); ok {
		loggedIn := slices.ContainsFunc(accounts, func(a Account) bool { return a.Active && a.OK })
		st.Accounts, st.LoginStatus = accounts, &loggedIn
	} else if apiLogin != nil {
		loggedIn := true
		st.Accounts, st.LoginStatus = []Account{{Login: *apiLogin, Active: true, OK: true}}, &loggedIn
	}
	return st
}

func ParseAccounts(raw string) ([]Account, bool) {
	v, err := serdejson.DecodeAny(strings.TrimSpace(raw))
	if err != nil {
		return nil, false
	}
	root, _ := v.(map[string]any)
	hosts, ok := root["hosts"].(map[string]any)
	if !ok {
		return nil, false
	}
	entry, found := hosts["github.com"]
	if !found && len(hosts) > 0 {
		entry, found = hosts[slices.Min(slices.Collect(maps.Keys(hosts)))], true
	}
	var list []any
	if found {
		if list, ok = entry.([]any); !ok {
			return nil, false
		}
	}
	var accounts []Account
	for _, item := range list {
		a, _ := item.(map[string]any)
		login, _ := a["login"].(string)
		if login = strings.TrimSpace(login); login == "" {
			continue
		}
		state, _ := a["state"].(string)
		active, _ := a["active"].(bool)
		accounts = append(accounts, Account{Login: login, Active: active, OK: asciiLower(state) == "success"})
	}
	return accounts, true
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

func lines(s string) []string {
	var out []string
	for s != "" {
		line, rest, terminated := strings.Cut(s, "\n")
		if terminated {
			line = strings.TrimSuffix(line, "\r")
		}
		out = append(out, line)
		s = rest
	}
	return out
}
