package killguard

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"
)

const WindowsHowTo = "正確做法（Windows）：只殺自己記下的 PID（`Stop-Process -Id <PID> -Force` 或 `taskkill /PID <PID> /F`），或指定 port 的行程（`Get-NetTCPConnection -LocalPort PORT | ForEach-Object { Stop-Process -Id $_.OwningProcess -Force }`）。"

func winBasename(p string) string {
	idx := strings.LastIndexAny(p, `/\`)
	if idx >= 0 {
		p = p[idx+1:]
	}
	p = asciiLower(p)
	return strings.TrimSuffix(p, ".exe")
}

func isASCIIAlpha(c rune) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isPositiveDigits(s string) bool {
	if s == "" || !allDigits(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return true
		}
	}
	return false
}

func isPositivePidList(s string) bool {
	if s == "" {
		return false
	}
	for _, part := range strings.Split(s, ",") {
		if !isPositiveDigits(strings.TrimSpace(part)) {
			return false
		}
	}
	return true
}

func isOwningProcessVar(s string) bool {
	l := asciiLower(strings.TrimSpace(s))
	return l == "$_.owningprocess" || l == "$psitem.owningprocess"
}

func normWinFlag(a string) (string, bool) {
	if strings.HasPrefix(a, "//") {
		return asciiLower(a[2:]), true
	}
	if strings.HasPrefix(a, "/") || strings.HasPrefix(a, "-") {
		return asciiLower(a[1:]), true
	}
	return "", false
}

func isPSFlagPrefix(flag, full string, minLen int) bool {
	return len(flag) >= minLen && strings.HasPrefix(full, flag)
}

func isNetTCPPortQuery(words []string) bool {
	w, ok := unwrapWrappers(words)
	if !ok || len(w) == 0 {
		return false
	}
	if winBasename(w[0]) != "get-nettcpconnection" {
		return false
	}
	for i := 1; i < len(w); i++ {
		flag, isFlag := normWinFlag(w[i])
		if !isFlag {
			continue
		}
		name, val, hasColon := strings.Cut(flag, ":")
		if isPSFlagPrefix(name, "localport", 5) {
			if hasColon {
				return isPositivePidList(val)
			}
			if i+1 < len(w) {
				return isPositivePidList(w[i+1])
			}
		}
	}
	return false
}

func pipelineStart(cmds []simple, idx int) int {
	j := idx
	for j > 0 && cmds[j].sep == '|' {
		j--
	}
	return j
}

func isSelectOwningProcess(words []string) bool {
	w, ok := unwrapWrappers(words)
	if !ok || len(w) == 0 {
		return false
	}
	name := winBasename(w[0])
	if name != "select-object" && name != "select" {
		return false
	}
	for i := 1; i < len(w); i++ {
		if asciiLower(w[i]) == "owningprocess" {
			return true
		}
	}
	return false
}

func isWhereFilter(words []string) bool {
	w, ok := unwrapWrappers(words)
	if !ok || len(w) == 0 {
		return false
	}
	name := winBasename(w[0])
	return name == "where-object" || name == "where" || name == "?"
}

func pipedFromNetTCPPort(cmds []simple, idx int, requireSelect bool) bool {
	if idx <= 0 || cmds[idx].sep != '|' {
		return false
	}
	start := pipelineStart(cmds, idx)
	if !isNetTCPPortQuery(cmds[start].words) {
		return false
	}
	sawSelect := false
	for k := start + 1; k < idx; k++ {
		if isSelectOwningProcess(cmds[k].words) {
			sawSelect = true
			continue
		}
		if isWhereFilter(cmds[k].words) {
			continue
		}
		return false
	}
	if requireSelect {
		return sawSelect
	}
	return true
}

func hasPortOwnerParenExpr(cmds []simple, idx int) bool {
	if idx+2 >= len(cmds) {
		return false
	}
	if cmds[idx+1].sep != '(' || cmds[idx+2].sep != ')' {
		return false
	}
	if !isNetTCPPortQuery(cmds[idx+1].words) {
		return false
	}
	return len(cmds[idx+2].words) > 0 && strings.HasPrefix(asciiLower(cmds[idx+2].words[0]), ".owningprocess")
}

func hasPortOwnerSubExpr(arg string, subs []string) bool {
	if !strings.EqualFold(arg, subPlaceholder+".OwningProcess") {
		return false
	}
	if len(subs) == 0 {
		return false
	}
	for _, sub := range subs {
		sc := parseShell(sub)
		if len(sc.cmds) == 1 && isNetTCPPortQuery(sc.cmds[0].words) {
			return true
		}
	}
	return false
}

func isKillMethod(word string) bool {
	l := asciiLower(word)
	return strings.HasSuffix(l, ".kill") || strings.HasSuffix(l, ".terminate")
}

func methodKillDeny() Verdict {
	return Verdict{Denied: true, Reason: "擋下 .Kill()／.Terminate()：不允許透過行程物件殺行程。" + WindowsHowTo}
}

func splitGluedBlock(words []string) []string {
	for _, head := range []string{"%", "?", "foreach-object", "foreach"} {
		if len(words[0]) > len(head) && strings.EqualFold(words[0][:len(head)], head) && words[0][len(head)] == '{' {
			return append([]string{words[0][:len(head)], words[0][len(head):]}, words[1:]...)
		}
	}
	return words
}

func isForEachName(name string) bool {
	return name == "foreach-object" || name == "%" || name == "foreach"
}

func checkWindows(cmds []simple, idx int, subs []string, depth int, c *ctx) (Verdict, bool) {
	s := &cmds[idx]
	if s.call && isKillMethod(s.words[len(s.words)-1]) {
		return methodKillDeny(), true
	}
	s.words = splitGluedBlock(s.words)
	if isForEachName(winBasename(s.words[0])) {
		return checkWindowsSimple(cmds, idx, subs, depth, c)
	}
	for i, word := range s.words {
		open := strings.TrimLeft(word, "{")
		start := i
		switch {
		case open != word && open != "":
		case strings.HasSuffix(word, "{") && !strings.HasSuffix(word, "${"):
			start, open = i+1, ""
		default:
			continue
		}
		var block []string
		if open != "" {
			block = append(block, open)
			start++
		}
		block = append(block, s.words[min(start, len(s.words)):]...)
		for len(block) > 0 {
			last := strings.TrimRight(block[len(block)-1], "}")
			if last != "" {
				block[len(block)-1] = last
				break
			}
			block = block[:len(block)-1]
		}
		if len(block) == 0 {
			continue
		}
		inner := []simple{{words: block}}
		if v, _ := checkWindowsSimple(inner, 0, subs, depth, c); v.Denied {
			return v, true
		}
	}
	return checkWindowsSimple(cmds, idx, subs, depth, c)
}

func checkWindowsSimple(cmds []simple, idx int, subs []string, depth int, c *ctx) (Verdict, bool) {
	s := &cmds[idx]
	w, ok := unwrapWrappers(s.words)
	if !ok || len(w) == 0 {
		return allow, false
	}
	name := winBasename(w[0])
	args := w[1:]
	switch name {
	case "taskkill":
		return checkTaskkill(args, cmds, idx, subs, c), true
	case "tskill":
		return Verdict{Denied: true, Reason: "擋下 tskill：不允許用 tskill 殺行程。" + WindowsHowTo}, true
	case "stop-process", "spps":
		return checkStopProcess(name, args, cmds, idx, subs, c), true
	case "kill":
		pipedDirect := s.sep == '|' && !isXargsHead(s.words)
		if isPowerShellKill(args, pipedDirect) {
			return checkStopProcess("kill", args, cmds, idx, subs, c), true
		}
		return allow, false
	case "wmic":
		return checkWMIC(args), true
	case "invoke-cimmethod", "icim", "invoke-wmimethod", "iwmi":
		return checkInvokeCimMethod(name, args, cmds, idx), true
	case "powershell", "pwsh":
		return checkPowerShellWrapper(args, depth, c), true
	case "cmd":
		return checkCmdWrapper(args, depth, c), true
	case "foreach-object", "%", "foreach":
		return checkForEachObject(args, cmds, idx, depth, c), true
	}
	return allow, false
}

func isXargsHead(words []string) bool {
	for _, x := range words {
		if !isAssignment(x) {
			return basename(x) == "xargs"
		}
	}
	return false
}

func isPowerShellKill(args []string, piped bool) bool {
	if piped {
		return true
	}
	for i, a := range args {
		if !strings.HasPrefix(a, "-") || len(a) < 2 {
			continue
		}
		flag := asciiLower(a[1:])
		name, _, _ := strings.Cut(flag, ":")
		switch {
		case name == "n" && i+1 < len(args) && !allDigits(args[i+1]),
			isPSFlagPrefix(name, "name", 2),
			isPSFlagPrefix(name, "processname", 4),
			isPSFlagPrefix(name, "inputobject", 2),
			name == "id",
			name == "force",
			name == "confirm",
			name == "whatif",
			name == "passthru",
			name == "erroraction",
			name == "ea":
			return true
		}
	}
	return false
}

func checkTaskkill(args []string, cmds []simple, idx int, subs []string, c *ctx) Verdict {
	if len(args) == 0 {
		return allow
	}
	portParen := hasPortOwnerParenExpr(cmds, idx)
	hasPID := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.ContainsAny(a, "*?") {
			if f, ok := normWinFlag(a); ok && f == "?" {
				return allow
			}
			return Verdict{Denied: true, Reason: "擋下 taskkill：不允許使用萬用字元比對行程。" + WindowsHowTo}
		}
		flag, isFlag := normWinFlag(a)
		if !isFlag {
			continue
		}
		key, val, hasColon := strings.Cut(flag, ":")
		switch key {
		case "?", "help":
			return allow
		case "im":
			return Verdict{Denied: true, Reason: "擋下 taskkill /IM：不允許依映像名稱殺行程（會誤殺其他 agent 或共用服務）。" + WindowsHowTo}
		case "fi":
			return Verdict{Denied: true, Reason: "擋下 taskkill /FI：不允許依篩選條件批次殺行程。" + WindowsHowTo}
		case "pid":
			hasPID = true
			target := val
			if !hasColon {
				if i+1 >= len(args) {
					if portParen {
						continue
					}
					return Verdict{Denied: true, Reason: "擋下 taskkill /PID：缺少數字 PID。" + WindowsHowTo}
				}
				i++
				target = args[i]
			}
			if strings.ContainsAny(target, "*?") {
				return Verdict{Denied: true, Reason: "擋下 taskkill /PID：不允許萬用字元 PID。" + WindowsHowTo}
			}
			if isPositiveDigits(target) {
				continue
			}
			if c.allowOwningProcessVar && isOwningProcessVar(target) {
				continue
			}
			if hasPortOwnerSubExpr(target, subs) {
				continue
			}
			return Verdict{Denied: true, Reason: fmt.Sprintf("擋下 taskkill /PID：目標 `%s` 不是數字 PID。%s", target, WindowsHowTo)}
		}
	}
	if !hasPID && !portParen {
		return Verdict{Denied: true, Reason: "擋下 taskkill：必須明確指定數字 /PID。" + WindowsHowTo}
	}
	return allow
}

func checkStopProcess(cmdName string, args []string, cmds []simple, idx int, subs []string, c *ctx) Verdict {
	piped := cmds[idx].sep == '|'
	portParen := hasPortOwnerParenExpr(cmds, idx)
	if piped {
		if pipedFromNetTCPPort(cmds, idx, true) {
			for _, a := range args {
				flag, isFlag := normWinFlag(a)
				if !isFlag {
					continue
				}
				key, _, _ := strings.Cut(flag, ":")
				if isPSFlagPrefix(key, "name", 1) || isPSFlagPrefix(key, "processname", 3) {
					return Verdict{Denied: true, Reason: fmt.Sprintf("擋下 %s：不允許用 -Name 比對行程名稱。%s", cmdName, WindowsHowTo)}
				}
			}
			return allow
		}
		return Verdict{Denied: true, Reason: fmt.Sprintf("擋下管線 %s：不可把 Get-Process 等管線物件直接送進 %s。%s", cmdName, cmdName, WindowsHowTo)}
	}

	var idTargets []string
	var posTargets []string
	sawIDFlag := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "}") {
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flag := asciiLower(a[1:])
			key, val, hasColon := strings.Cut(flag, ":")
			switch {
			case isPSFlagPrefix(key, "name", 1) || isPSFlagPrefix(key, "processname", 3):
				return Verdict{Denied: true, Reason: fmt.Sprintf("擋下 %s -Name：不允許依行程名稱殺行程。%s", cmdName, WindowsHowTo)}
			case isPSFlagPrefix(key, "inputobject", 2):
				return Verdict{Denied: true, Reason: fmt.Sprintf("擋下 %s -InputObject：不允許傳入行程物件批次殺行程。%s", cmdName, WindowsHowTo)}
			case key == "id":
				sawIDFlag = true
				if hasColon {
					idTargets = append(idTargets, val)
				} else if i+1 < len(args) {
					i++
					idTargets = append(idTargets, args[i])
				}
			case key == "erroraction" || key == "ea" || key == "warningaction" || key == "wa" || key == "informationaction" || key == "outvariable" || key == "errorvariable":
				if !hasColon && i+1 < len(args) {
					i++
				}
			}
			continue
		}
		posTargets = append(posTargets, a)
	}

	targets := append(idTargets, posTargets...)
	if len(targets) == 0 {
		if portParen {
			return allow
		}
		if sawIDFlag {
			return Verdict{Denied: true, Reason: fmt.Sprintf("擋下 %s -Id：目標不是數字 PID 或指定 port 的 OwningProcess。%s", cmdName, WindowsHowTo)}
		}
		return Verdict{Denied: true, Reason: fmt.Sprintf("擋下 %s：缺少明確的數字 PID。%s", cmdName, WindowsHowTo)}
	}
	for _, t := range targets {
		if isPositivePidList(t) {
			continue
		}
		if c.allowOwningProcessVar && isOwningProcessVar(t) {
			continue
		}
		if hasPortOwnerSubExpr(t, subs) {
			continue
		}
		return Verdict{Denied: true, Reason: fmt.Sprintf("擋下 %s：目標 `%s` 不是數字 PID。%s", cmdName, t, WindowsHowTo)}
	}
	return allow
}

func isLiteralProcessIDFilter(s string) bool {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, `"'`)
	s = strings.TrimSpace(s)
	l := asciiLower(s)
	if strings.ContainsAny(l, "*?%") {
		return false
	}
	if strings.Contains(l, " or ") || strings.Contains(l, " and ") || strings.Contains(l, " like ") {
		return false
	}
	lhs, rhs, ok := strings.Cut(l, "=")
	if !ok {
		return false
	}
	lhs = strings.TrimSpace(lhs)
	rhs = strings.TrimSpace(strings.Trim(rhs, `"'`))
	return (lhs == "processid" || lhs == "handle") && isPositiveDigits(rhs)
}

func checkWMIC(args []string) Verdict {
	isProcess := false
	hasWhere := false
	whereExpr := ""
	kills := false
	for i := 0; i < len(args); i++ {
		l := asciiLower(args[i])
		if strings.HasPrefix(l, "/") {
			continue
		}
		if l == "process" {
			isProcess = true
			continue
		}
		if l == "path" && i+1 < len(args) && asciiLower(args[i+1]) == "win32_process" {
			isProcess = true
			i++
			continue
		}
		if !isProcess {
			continue
		}
		if l == "where" && i+1 < len(args) {
			hasWhere = true
			i++
			whereExpr = args[i]
			continue
		}
		if l == "delete" {
			kills = true
		}
		if l == "call" && i+1 < len(args) && asciiLower(args[i+1]) == "terminate" {
			kills = true
			i++
		}
	}
	if !isProcess || !kills {
		return allow
	}
	if hasWhere && isLiteralProcessIDFilter(whereExpr) {
		return allow
	}
	return Verdict{Denied: true, Reason: "擋下 wmic process：不允許用 wmic 批次終止行程。" + WindowsHowTo}
}

func isCimLiteralPidSource(cmds []simple, idx int) bool {
	if idx <= 0 || cmds[idx].sep != '|' {
		return false
	}
	start := pipelineStart(cmds, idx)
	w, ok := unwrapWrappers(cmds[start].words)
	if !ok || len(w) == 0 {
		return false
	}
	name := winBasename(w[0])
	if name != "get-ciminstance" && name != "gcim" && name != "get-wmiobject" && name != "gwmi" {
		return false
	}
	for i := 1; i < len(w); i++ {
		if strings.HasPrefix(w[i], "-") {
			key := asciiLower(w[i][1:])
			if isPSFlagPrefix(key, "filter", 2) && i+1 < len(w) {
				return isLiteralProcessIDFilter(w[i+1])
			}
		}
	}
	return false
}

func checkInvokeCimMethod(cmdName string, args []string, cmds []simple, idx int) Verdict {
	terminates := false
	literalFilter := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		l := asciiLower(a)
		if l == "terminate" {
			terminates = true
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			key, val, hasColon := strings.Cut(asciiLower(a[1:]), ":")
			if isPSFlagPrefix(key, "methodname", 1) || isPSFlagPrefix(key, "name", 1) {
				if !hasColon && i+1 < len(args) {
					i++
					val = asciiLower(args[i])
				}
				if val == "terminate" {
					terminates = true
				}
			}
			if isPSFlagPrefix(key, "query", 1) || isPSFlagPrefix(key, "filter", 2) {
				q := val
				if !hasColon && i+1 < len(args) {
					i++
					q = args[i]
				}
				if _, afterWhere, ok := strings.Cut(asciiLower(q), " where "); ok && isLiteralProcessIDFilter(afterWhere) {
					literalFilter = true
				} else if isLiteralProcessIDFilter(q) {
					literalFilter = true
				}
			}
		}
	}
	if !terminates {
		return allow
	}
	if literalFilter || isCimLiteralPidSource(cmds, idx) {
		return allow
	}
	return Verdict{Denied: true, Reason: fmt.Sprintf("擋下 %s Terminate：不允許透過 CIM/WMI 批次終止行程。%s", cmdName, WindowsHowTo)}
}

func decodeUTF16LEBase64(b64 string) (string, bool) {
	b64 = strings.TrimSpace(b64)
	if b64 == "" {
		return "", false
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(b64)
		if err != nil {
			return "", false
		}
	}
	if len(raw) == 0 {
		return "", false
	}
	if len(raw)%2 == 0 {
		u16 := make([]uint16, len(raw)/2)
		for i := 0; i < len(u16); i++ {
			u16[i] = binary.LittleEndian.Uint16(raw[2*i : 2*i+2])
		}
		return string(utf16.Decode(u16)), true
	}
	return string(raw), true
}

func checkPowerShellWrapper(args []string, depth int, c *ctx) Verdict {
	i := 0
	for i < len(args) {
		a := args[i]
		flag, isFlag := normWinFlag(a)
		if !isFlag {
			break
		}
		switch {
		case flag == "e" || flag == "ec" || isPSFlagPrefix(flag, "encodedcommand", 2):
			if i+1 < len(args) {
				if decoded, ok := decodeUTF16LEBase64(args[i+1]); ok {
					return checkDepth(decoded, depth+1, c)
				}
			}
			return allow
		case isPSFlagPrefix(flag, "command", 1):
			if i+1 < len(args) {
				return checkDepth(strings.Join(args[i+1:], " "), depth+1, c)
			}
			return allow
		case isPSFlagPrefix(flag, "file", 1):
			return allow
		case flag == "ep" || flag == "w" || flag == "of" || flag == "if" || flag == "wd" ||
			isPSFlagPrefix(flag, "executionpolicy", 2) ||
			isPSFlagPrefix(flag, "windowstyle", 1) ||
			isPSFlagPrefix(flag, "outputformat", 2) ||
			isPSFlagPrefix(flag, "inputformat", 2) ||
			isPSFlagPrefix(flag, "workingdirectory", 2) ||
			isPSFlagPrefix(flag, "settingsfile", 2) ||
			isPSFlagPrefix(flag, "configurationname", 4):
			i += 2
		default:
			i++
		}
	}
	if i < len(args) {
		return checkDepth(strings.Join(args[i:], " "), depth+1, c)
	}
	return allow
}

func checkCmdWrapper(args []string, depth int, c *ctx) Verdict {
	for i := 0; i < len(args); i++ {
		flag, isFlag := normWinFlag(args[i])
		if !isFlag {
			continue
		}
		if flag == "c" || flag == "k" {
			if i+1 < len(args) {
				return checkDepth(strings.Join(args[i+1:], " "), depth+1, c)
			}
			return allow
		}
	}
	return allow
}

func extractScriptBlock(args []string) (string, bool) {
	start := -1
	for i, a := range args {
		if a == "{" || strings.HasPrefix(a, "{") {
			start = i
			break
		}
	}
	if start < 0 {
		return "", false
	}
	var parts []string
	for i := start; i < len(args); i++ {
		tok := args[i]
		if i == start {
			tok = strings.TrimPrefix(tok, "{")
		}
		if i == len(args)-1 {
			tok = strings.TrimSuffix(tok, "}")
		}
		if tok != "" {
			parts = append(parts, tok)
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, " "), true
}

func checkForEachObject(args []string, cmds []simple, idx int, depth int, c *ctx) Verdict {
	block, ok := extractScriptBlock(args)
	if !ok {
		for _, a := range args {
			_, val, hasColon := strings.Cut(a, ":")
			if !hasColon {
				val = a
			}
			if cmds[idx].sep == '|' && (strings.EqualFold(val, "kill") || strings.EqualFold(val, "terminate")) {
				return methodKillDeny()
			}
		}
		return allow
	}
	prev := c.allowOwningProcessVar
	if pipedFromNetTCPPort(cmds, idx, false) {
		c.allowOwningProcessVar = true
	}
	v := checkDepth(block, depth+1, c)
	c.allowOwningProcessVar = prev
	return v
}
