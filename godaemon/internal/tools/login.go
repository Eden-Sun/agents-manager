package tools

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

var ClaudeLoginArgs = []string{"auth", "status", "--json"}

func LoginStatusArgs(kind string) []string {
	switch kind {
	case codexKind:
		return []string{"login", "status"}
	case grokKind, agyKind:
		return []string{"models"}
	case museKind:
		return muse.LoginStatusArgs[:]
	}
	return nil
}

func LoginProbeStderr(kind string) string {
	if kind == agyKind || kind == museKind {
		return "2>&1"
	}
	return "2>/dev/null"
}

func LoginProbeArgs(kind, host string) []string {
	if kind == claudeKind {
		if host == LocalHost {
			return ClaudeLoginArgs
		}
		return nil
	}
	return LoginStatusArgs(kind)
}

func IdentityLoginCommand(kind string, env map[string]string, powershell bool) (string, bool) {
	return IdentityLoginCommandAt(kind, "", env, powershell)
}

func IdentityLoginCommandAt(kind, binPath string, env map[string]string, powershell bool) (string, bool) {
	var login string
	switch kind {
	case claudeKind:
		login = "claude auth login"
	case codexKind:
		login = "codex login --device-auth"
	case grokKind:
		login = "grok login"
	case agyKind:
		login = "agy"
	case museKind:
		login = muse.LoginCommand
	default:
		return "", false
	}
	if powershell {
		return powerShellCommand(login, binPath, env), true
	}
	return withIdentityEnv(login, env), true
}

func IdentityLogoutCommand(kind string, env map[string]string, powershell bool) (string, bool) {
	return IdentityLogoutCommandAt(kind, "", env, powershell)
}

func IdentityLogoutCommandAt(kind, binPath string, env map[string]string, powershell bool) (string, bool) {
	var logout string
	switch kind {
	case claudeKind:
		logout = "claude auth logout"
	case codexKind:
		logout = "codex logout"
	case grokKind:
		logout = "grok logout"
	case agyKind:
		logout = `sh -c 'rm -f "$HOME/.gemini/antigravity-cli/antigravity-oauth-token"'`
	case museKind:
		logout = muse.LogoutCommand
	default:
		return "", false
	}
	if powershell {
		if kind == agyKind {
			return powerShellAgyLogout(env["HOME"]), true
		}
		return powerShellCommand(logout, binPath, env), true
	}
	return withIdentityEnv(logout, env), true
}

func withIdentityEnv(cmd string, env map[string]string) string {
	var prefix []string
	for _, k := range sortedKeys(env) {
		if ValidEnvName(k) {
			prefix = append(prefix, k+"="+hosts.SHQuote(env[k]))
		}
	}
	if len(prefix) == 0 {
		return cmd
	}
	return "env " + strings.Join(prefix, " ") + " " + cmd
}

func powerShellCommand(cmd, binPath string, env map[string]string) string {
	words := strings.Fields(cmd)
	var names, values []string
	for len(words) > 0 {
		k, v, ok := strings.Cut(words[0], "=")
		if !ok || !ValidEnvName(k) {
			break
		}
		names, values = append(names, k), append(values, v)
		words = words[1:]
	}
	if len(words) > 0 && binPath != "" && strings.ContainsAny(binPath, `/\`) {
		words[0] = "& " + psQuote(binPath)
	}
	for _, k := range sortedKeys(env) {
		if ValidEnvName(k) {
			names, values = append(names, k), append(values, env[k])
		}
	}
	run := strings.Join(words, " ")
	if len(names) == 0 {
		return run
	}
	var save, set, restore strings.Builder
	for i, k := range names {
		fmt.Fprintf(&save, "$o%d = $env:%s; ", i, k)
		fmt.Fprintf(&set, "$env:%s = %s; ", k, psQuote(values[i]))
		fmt.Fprintf(&restore, "$env:%s = $o%d; ", k, i)
	}
	return "& { " + save.String() + "try { " + set.String() + run + " } finally { " + restore.String() + "} }"
}

const AgyTokenRelPath = ".gemini/antigravity-cli/antigravity-oauth-token"

func powerShellAgyLogout(home string) string {
	path := `"$env:USERPROFILE/` + AgyTokenRelPath + `"`
	if home != "" {
		path = psQuote(home + "/" + AgyTokenRelPath)
	}
	return "Remove-Item -Force -ErrorAction SilentlyContinue -LiteralPath " + path
}

var psSingleQuotes = strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019", "\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")

func psQuote(v string) string {
	return "'" + psSingleQuotes.Replace(v) + "'"
}

func LoginAnswerToCache(local bool, kind string, loggedIn bool) *bool {
	if !local && !loggedIn && kind == claudeKind {
		return nil
	}
	return &loggedIn
}

func LogoutResult(recheck *bool) bool {
	return recheck != nil && *recheck
}

func ReadLoginAnswer(kind, body string) (*bool, *string, *string) {
	text := trimSpace(body)
	if text == "" {
		return nil, nil, nil
	}
	switch kind {
	case claudeKind:
		obj, ok := jsonObject(text)
		if !ok {
			return nil, nil, nil
		}
		var li *bool
		if raw, ok := obj["loggedIn"]; ok {
			li = asBool(raw)
		} else if raw, ok := obj["logged_in"]; ok {
			li = asBool(raw)
		}
		return li, asString(obj["email"]), ClaudePlanLabel(trimmedString(obj["subscriptionType"]), trimmedString(obj["planTier"]))
	case codexKind:
		if strings.Contains(strings.ToLower(text), "not logged in") {
			return boolPtr(false), nil, nil
		}
		if line, ok := findLine(text, "logged in"); ok {
			return boolPtr(true), accountAfter(line, " using ", "."), nil
		}
	case grokKind:
		low := strings.ToLower(text)
		if strings.Contains(low, "not authenticated") || strings.Contains(low, "not logged in") {
			return boolPtr(false), nil, nil
		}
		if line, ok := findLine(text, "logged in"); ok {
			return boolPtr(true), accountAfter(line, " with ", "."), nil
		}
	case agyKind:
		low := strings.ToLower(text)
		if strings.Contains(low, "please sign in") || strings.Contains(low, "sign in to") {
			return boolPtr(false), nil, nil
		}
		for _, l := range rustLines(text) {
			if strings.Contains(l, "\t") {
				return boolPtr(true), nil, nil
			}
		}
	case museKind:
		if in, known := muse.ReadLoginAnswer(text); known {
			return &in, nil, nil
		}
	}
	return nil, nil, nil
}

func findLine(text, needle string) (string, bool) {
	for _, l := range rustLines(text) {
		if strings.Contains(strings.ToLower(l), needle) {
			return l, true
		}
	}
	return "", false
}

func accountAfter(line, sep, trailing string) *string {
	_, rhs, ok := strings.Cut(line, sep)
	if !ok {
		return nil
	}
	v := strings.TrimRight(trimSpace(rhs), trailing)
	if v == "" {
		return nil
	}
	return &v
}

func ReadLoginExpiresAt(kind, body string) *int64 {
	if kind != claudeKind {
		return nil
	}
	obj, ok := jsonObject(trimSpace(body))
	if !ok {
		return nil
	}
	raw := asString(obj["loginExpiresAt"])
	if raw == nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339, *raw)
	if err != nil {
		return nil
	}
	ms := t.UnixMilli()
	return &ms
}

func jsonObject(text string) (map[string]any, bool) {
	i := strings.Index(text, "{")
	j := strings.LastIndex(text, "}")
	if i < 0 || j < 0 || j < i {
		return nil, false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(text[i:j+1]), &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

func asBool(v any) *bool {
	b, ok := v.(bool)
	if !ok {
		return nil
	}
	return &b
}

func asString(v any) *string {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	return &s
}

type IdentityProbe struct {
	Name string
	Kind string
	Bin  string
	Env  map[string]string
	Args []string
}

func IdentityProbeSh(items []IdentityProbe) string {
	var b strings.Builder
	for _, it := range items {
		args := it.Args
		if args == nil {
			args = LoginStatusArgs(it.Kind)
		}
		if args == nil {
			continue
		}
		fmt.Fprintf(&b, "printf 'AM_IDENT_BEGIN %%s\\n' %s\n", hosts.SHQuote(it.Name))
		b.WriteString("(")
		for _, k := range sortedKeys(it.Env) {
			if ValidEnvName(k) {
				fmt.Fprintf(&b, " %s=%s; export %s;", k, hosts.SHQuote(it.Env[k]), k)
			}
		}
		b.WriteString(" __AM_IDENT_BODY=$( ")
		b.WriteString(" " + muse.VersionEnvPrefix + " " + hosts.SHQuote(it.Bin))
		for _, a := range args {
			b.WriteString(" " + hosts.SHQuote(a))
		}
		fmt.Fprintf(&b, " %s </dev/null ); __AM_IDENT_RC=$?;", LoginProbeStderr(it.Kind))
		b.WriteString(` printf '%s\n' "$__AM_IDENT_BODY" | sed 's/^/AM_IDENT_OUT /'; printf '\nAM_IDENT_RC %s %s\n' `)
		fmt.Fprintf(&b, "%s \"$__AM_IDENT_RC\" )\n", hosts.SHQuote(it.Name))
		fmt.Fprintf(&b, "printf '\\nAM_IDENT_END %%s\\n' %s\n", hosts.SHQuote(it.Name))
	}
	return b.String()
}

type identBlock struct {
	open string
	body strings.Builder
	rc   *int
}

func ParseIdentityProbe(out string, kinds map[string]string, now string) map[string]IdentityInfo {
	m := make(map[string]IdentityInfo)
	var cur *identBlock
	for _, raw := range rustLines(out) {
		l := trimEnd(raw)
		if name, ok := strings.CutPrefix(l, "AM_IDENT_BEGIN "); ok {
			cur = &identBlock{open: trimSpace(name)}
			continue
		}
		if name, ok := strings.CutPrefix(l, "AM_IDENT_END "); ok {
			if cur == nil {
				continue
			}
			blk := cur
			cur = nil
			if blk.open != trimSpace(name) {
				continue
			}
			kind, ok := kinds[blk.open]
			if !ok {
				continue
			}
			m[blk.open] = identityFromBlock(blk, kind, now)
			continue
		}
		if rest, ok := strings.CutPrefix(l, "AM_IDENT_RC "); ok {
			if cur != nil {
				fields := strings.Fields(rest)
				if len(fields) > 0 && fields[0] == cur.open {
					cur.rc = nil
					if len(fields) > 1 {
						if v, err := strconv.Atoi(fields[1]); err == nil {
							cur.rc = &v
						}
					}
				}
			}
			continue
		}
		if answer, ok := strings.CutPrefix(l, "AM_IDENT_OUT "); ok {
			if cur != nil {
				cur.body.WriteString(answer)
				cur.body.WriteByte('\n')
			}
		}
	}
	return m
}

func identityFromBlock(blk *identBlock, kind, now string) IdentityInfo {
	body := blk.body.String()
	loggedIn, account, plan := ReadLoginAnswer(kind, body)
	var expires *int64
	if loggedIn != nil && *loggedIn {
		expires = ReadLoginExpiresAt(kind, body)
	}
	var reason *string
	switch {
	case blk.rc != nil && *blk.rc != 0:
		reason = strPtr(fmt.Sprintf("auth status 指令失敗（exit code %d）", *blk.rc))
	case blk.rc == nil:
		reason = strPtr("auth status probe 沒有完成")
	case loggedIn == nil:
		reason = strPtr("auth status 輸出無法解析")
	}
	var basis *string
	switch {
	case reason != nil:
		basis = reason
	case loggedIn != nil && *loggedIn:
		basis = strPtr("auth status 回報已登入")
	case loggedIn != nil:
		basis = strPtr("auth status 回報未登入")
	}
	return IdentityInfo{
		Name:           blk.open,
		Kind:           kind,
		LoggedIn:       loggedIn,
		Reason:         reason,
		Account:        account,
		Plan:           plan,
		LoginExpiresAt: expires,
		Source:         SourceConfig,
		CheckedAt:      strPtr(now),
		Basis:          basis,
	}
}

func strPtr(s string) *string {
	return &s
}

func CarryOver(info *IdentityInfo, prev *IdentityInfo) {
	if prev == nil {
		return
	}
	if info.LoggedIn == nil && prev.LoggedIn != nil {
		nowBasis := "本次檢查沒有結果"
		if info.Reason != nil {
			nowBasis = *info.Reason
		}
		info.LoggedIn = prev.LoggedIn
		info.LoginExpiresAt = prev.LoginExpiresAt
		if prev.Reason != nil {
			info.Reason = prev.Reason
		}
		when := "時間不明"
		if prev.CheckedAt != nil {
			when = *prev.CheckedAt
		}
		info.CheckedAt = prev.CheckedAt
		info.Basis = strPtr(fmt.Sprintf("沿用 %s 的結果；本次：%s", when, nowBasis))
	}
	if info.Account == nil {
		info.Account = prev.Account
	}
	if info.Plan == nil {
		info.Plan = prev.Plan
	}
}

func AgyLoginRecheckDue(kind string, logout, alreadyLoggedIn, cliActive bool, now, next time.Time) bool {
	return kind == agyKind && !logout && !alreadyLoggedIn && cliActive && !now.Before(next)
}

type LoginChange struct {
	Changed        bool
	BecameLoggedIn bool
}

func RecordIdentityLogin(ht *HostTools, name string, loggedIn *bool, account, plan *string, now string) LoginChange {
	if ht == nil {
		return LoginChange{}
	}
	info, ok := ht.Identities[name]
	if !ok || (loggedIn == nil && account == nil && plan == nil) {
		return LoginChange{}
	}
	before := identityLoginFields(info)
	if loggedIn != nil {
		info.LoggedIn = loggedIn
		info.CheckedAt = strPtr(now)
		info.Basis = strPtr("登入後重新驗證")
	}
	if account != nil {
		info.Account = account
	}
	if plan != nil {
		info.Plan = plan
	}
	ht.Identities[name] = info
	return LoginChange{
		Changed:        before != identityLoginFields(info),
		BecameLoggedIn: info.LoggedIn != nil && *info.LoggedIn && !(before.loggedIn != nil && *before.loggedIn),
	}
}

type loginFields struct {
	loggedIn *bool
	account  string
	plan     string
	hasAcc   bool
	hasPlan  bool
}

func identityLoginFields(i IdentityInfo) loginFields {
	f := loginFields{loggedIn: i.LoggedIn}
	if i.Account != nil {
		f.account, f.hasAcc = *i.Account, true
	}
	if i.Plan != nil {
		f.plan, f.hasPlan = *i.Plan, true
	}
	return f
}

func RecordIdentityLoginExpiry(ht *HostTools, name string, set bool, expires *int64) bool {
	if !set || ht == nil {
		return false
	}
	info, ok := ht.Identities[name]
	if !ok {
		return false
	}
	changed := !sameInt64(info.LoginExpiresAt, expires)
	info.LoginExpiresAt = expires
	ht.Identities[name] = info
	return changed
}

func sameInt64(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func RecordIdentityLoggedOut(ht *HostTools, name, reason, now string) bool {
	if ht == nil {
		return false
	}
	info, ok := ht.Identities[name]
	if !ok {
		return false
	}
	before := identityLoginFields(info)
	info.LoggedIn = boolPtr(false)
	info.Account = nil
	info.Plan = nil
	info.Reason = strPtr(reason)
	info.CheckedAt = strPtr(now)
	info.Basis = strPtr(reason)
	ht.Identities[name] = info
	return before != identityLoginFields(info)
}

func ClearIdentityLoggedOut(ht *HostTools, name, reason, now string) bool {
	if ht == nil {
		return false
	}
	info, ok := ht.Identities[name]
	if !ok || info.LoggedIn == nil || *info.LoggedIn {
		return false
	}
	info.LoggedIn = nil
	info.Reason = strPtr(reason)
	info.CheckedAt = strPtr(now)
	info.Basis = strPtr(reason)
	ht.Identities[name] = info
	return true
}

func trimmedString(raw any) *string {
	v, ok := raw.(string)
	if !ok {
		return nil
	}
	if v = strings.TrimSpace(v); v == "" {
		return nil
	}
	return &v
}

func knownClaudePlan(raw string) (string, bool) {
	low := strings.ToLower(raw)
	for strings.HasPrefix(low, "default_") {
		low = strings.TrimPrefix(low, "default_")
	}
	for strings.HasPrefix(low, "claude_") {
		low = strings.TrimPrefix(low, "claude_")
	}
	switch {
	case strings.Contains(low, "ultra"):
		return "Ultra", true
	case strings.Contains(low, "20x"):
		return "Max 20x", true
	case strings.Contains(low, "5x"):
		return "Max 5x", true
	}
	switch low {
	case "max":
		return "Max", true
	case "pro":
		return "Pro", true
	case "team":
		return "Team", true
	case "team_premium", "premium":
		return "Team Premium", true
	case "enterprise":
		return "Enterprise", true
	case "free":
		return "Free", true
	}
	return "", false
}

func ClaudePlanLabel(subscription, tier *string) *string {
	raw := tier
	if raw != nil {
		if v := strings.TrimSpace(*raw); v == "" || strings.EqualFold(v, "other") {
			raw = nil
		}
	}
	if raw == nil {
		raw = subscription
	}
	if raw == nil {
		return nil
	}
	if label, ok := knownClaudePlan(*raw); ok {
		return &label
	}
	v := *raw
	return &v
}
