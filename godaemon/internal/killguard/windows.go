package killguard

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

type Mode int

const (
	ModePOSIX Mode = iota
	ModeWindowsBash
	ModePowerShell
	modeCmdShell
)

var hostOS = runtime.GOOS

func modeFor(provider string, payload any) Mode {
	if hostOS != "windows" {
		return ModePOSIX
	}
	tool := ""
	if obj, ok := payload.(map[string]any); ok {
		tool, _ = obj["tool_name"].(string)
	}
	if provider == "codex" || provider == "agy" || tool == "PowerShell" {
		return ModePowerShell
	}
	return ModeWindowsBash
}

const WindowsHowTo = "正確做法（Windows）：只殺自己記下的 PID（`Stop-Process -Id <PID> -Force` 或 `taskkill /PID <PID> /F`），或指定 port 的行程（`Get-NetTCPConnection -LocalPort PORT | ForEach-Object { Stop-Process -Id $_.OwningProcess -Force }`）。"

func winDeny(what string) Verdict {
	return Verdict{Denied: true, Reason: "擋下 " + what + "。" + WindowsHowTo}
}

const groupMark = '\x00'

type pipeInfo struct {
	stages                              int
	port, selected, other               bool
	processQuery, literalProcessIDQuery bool
}

func (p pipeInfo) fromPort(needSelect bool) bool {
	return p.port && !p.other && (p.selected || !needSelect)
}

type winCmd struct {
	words         []string
	input, dollar pipeInfo
}

type winScript struct {
	cmds       []winCmd
	subs       []string
	groups     [][][]string
	methodKill bool
	unclosed   bool
}

type winFrame struct {
	words  []string
	cur    []rune
	has    bool
	pipe   pipeInfo
	dollar pipeInfo
	direct [][]string
	close  rune
	each   bool
}

func winQuote(r rune, ps bool) rune {
	switch {
	case r == '"' || ps && (r == '“' || r == '”' || r == '„'):
		return '"'
	case ps && (r == '\'' || r == '‘' || r == '’' || r == '‚' || r == '‛'):
		return '\''
	}
	return 0
}

func parseWindows(text string, ps bool) winScript {
	chars := []rune(text)
	var s winScript
	var stack []winFrame
	var f winFrame
	escape := '^'
	if ps {
		escape = '`'
	}
	flush := func() {
		if f.has {
			f.words = append(f.words, string(f.cur))
			f.cur, f.has = nil, false
		}
	}
	end := func(pipe bool) {
		flush()
		if len(f.words) == 0 {
			if !pipe {
				return
			}
		} else {
			s.cmds = append(s.cmds, winCmd{words: f.words, input: f.pipe, dollar: f.dollar})
			f.direct = append(f.direct, f.words)
		}
		if pipe {
			f.pipe = s.addStage(f.pipe, f.words)
		} else {
			f.pipe = pipeInfo{}
		}
		f.words = nil
	}
	put := func(r ...rune) {
		f.cur = append(f.cur, r...)
		f.has = true
	}
	for i := 0; i < len(chars); i++ {
		c := chars[i]
		next := rune(0)
		if i+1 < len(chars) {
			next = chars[i+1]
		}
		quote := winQuote(c, ps)
		switch {
		case c == escape && next != 0:
			i++
			if next == '\r' && i+1 < len(chars) && chars[i+1] == '\n' {
				i++
				next = '\n'
			}
			if next == '\n' {
				flush()
			} else {
				put(next)
			}
		case ps && c == '@' && (winQuote(next, ps) != 0) && i+2 < len(chars) && (chars[i+2] == '\n' || chars[i+2] == '\r'):
			kind := winQuote(next, ps)
			j := i + 3
			for ; j+1 < len(chars) && !(chars[j-1] == '\n' && winQuote(chars[j], ps) == kind && chars[j+1] == '@'); j++ {
			}
			if j+1 >= len(chars) {
				s.unclosed = true
				return s
			}
			put()
			i = j + 1
		case quote != 0:
			put()
			j := i + 1
			for ; j < len(chars); j++ {
				d := chars[j]
				if winQuote(d, ps) == quote {
					if ps && j+1 < len(chars) && winQuote(chars[j+1], ps) == quote {
						put(d)
						j++
						continue
					}
					break
				}
				if ps && quote == '"' && d == escape && j+1 < len(chars) {
					j++
					put(chars[j])
					continue
				}
				if ps && quote == '"' && d == '$' && j+1 < len(chars) && chars[j+1] == '(' {
					end := closingParen(chars, j+1)
					if end < 0 {
						s.unclosed = true
						return s
					}
					s.subs = append(s.subs, string(chars[j+2:end]))
					j = end
					put([]rune(subPlaceholder)...)
					continue
				}
				put(d)
			}
			if j >= len(chars) {
				s.unclosed = true
				return s
			}
			i = j
		case ps && c == '<' && next == '#':
			for i += 2; i+1 < len(chars) && !(chars[i] == '#' && chars[i+1] == '>'); i++ {
			}
			i++
		case ps && c == '#' && !f.has:
			for i+1 < len(chars) && chars[i+1] != '\n' {
				i++
			}
		case c == ' ' || c == '\t' || c == '\r':
			flush()
		case c == '&' && f.has && strings.HasSuffix(string(f.cur[len(f.cur)-1:]), ">"):
			put(c)
		case c == '|' && next != '|':
			end(true)
		case c == ';' && ps || c == '&' || c == '|':
			end(false)
			if next == c {
				i++
			}
		case c == '\n':
			flush()
			if len(f.words) > 0 {
				end(false)
			}
		case c == '(' || ps && c == '{':
			method := asciiLower(string(f.cur[max(0, len(f.cur)-10):]))
			if c == '(' && ps && (strings.HasSuffix(method, ".kill") || strings.HasSuffix(method, ".terminate")) {
				s.methodKill = true
			}
			child := winFrame{close: ')', dollar: f.dollar, each: strings.HasSuffix(method, ".foreach")}
			if c == '{' {
				flush()
				child.close = '}'
				if f.pipe.stages > 0 {
					child.dollar = f.pipe
				}
			}
			stack = append(stack, f)
			f = child
		case c == f.close && len(stack) > 0:
			end(false)
			group := f.direct
			if f.each && len(group) == 1 && len(group[0]) == 1 && isKillName(group[0][0]) {
				s.methodKill = true
			}
			f, stack = stack[len(stack)-1], stack[:len(stack)-1]
			if c == ')' {
				put([]rune(string(groupMark) + strconv.Itoa(len(s.groups)))...)
				put(groupMark)
				s.groups = append(s.groups, group)
			}
		default:
			put(c)
		}
	}
	for {
		end(false)
		if len(stack) == 0 {
			return s
		}
		f, stack = stack[len(stack)-1], stack[:len(stack)-1]
	}
}

func closingParen(chars []rune, open int) int {
	depth := 0
	for i := open; i < len(chars); i++ {
		switch chars[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func isKillName(s string) bool {
	return strings.EqualFold(s, "kill") || strings.EqualFold(s, "terminate")
}

func (s *winScript) isPortOwner(word string) bool {
	word = strings.TrimLeft(word, "$@")
	if len(word) == 0 || word[0] != groupMark {
		return false
	}
	id, rest, ok := strings.Cut(word[1:], string(groupMark))
	n, err := strconv.Atoi(id)
	if !ok || err != nil || n >= len(s.groups) || !strings.EqualFold(rest, ".OwningProcess") {
		return false
	}
	return len(s.groups[n]) == 1 && isNetTCPPortQuery(s.groups[n][0])
}

func (s *winScript) addStage(p pipeInfo, words []string) pipeInfo {
	words = winStrip(words)
	name, args := "", []string(nil)
	if len(words) > 0 {
		name, args = winBasename(words[0]), words[1:]
	}
	first := p.stages == 0
	p.stages++
	switch {
	case first && len(words) == 1 && s.isPortOwner(words[0]):
		p.port, p.selected = true, true
	case first:
		p.port = isNetTCPPortQuery(words)
		if slices.Contains([]string{"get-ciminstance", "gcim", "get-wmiobject", "gwmi"}, name) {
			p.literalProcessIDQuery = hasLiteralProcessID(args)
			p.processQuery = !p.literalProcessIDQuery && strings.Contains(asciiLower(strings.Join(args, " ")), "win32_process")
		}
	case (name == "select-object" || name == "select") && slices.ContainsFunc(args, func(a string) bool { return strings.EqualFold(a, "OwningProcess") }):
		p.selected = true
	case name == "where-object" || name == "where" || name == "?":
	default:
		p.other = true
	}
	return p
}

func winStrip(words []string) []string {
	words, _ = stripRedirects(words)
	for len(words) > 0 {
		w := words[0]
		switch {
		case strings.HasPrefix(w, "$") && len(words) > 1 && words[1] == "=":
			words = words[2:]
		case strings.HasPrefix(w, "$") && strings.Contains(w, "="):
			_, rest, _ := strings.Cut(w, "=")
			words = append([]string{rest}, words[1:]...)
		case w == "" || w == "." || strings.EqualFold(w, "return") || strings.EqualFold(w, "call"):
			words = words[1:]
		default:
			return words
		}
	}
	return words
}

func winBasename(p string) string {
	p = asciiLower(p[strings.LastIndexAny(p, `/\`)+1:])
	return strings.TrimPrefix(strings.TrimSuffix(p, ".exe"), "@")
}

func winFlag(a string) (name, value string, hasValue, ok bool) {
	for _, prefix := range []string{"//", "/", "-", "–"} {
		if rest, found := strings.CutPrefix(a, prefix); found && rest != "" {
			name, value, hasValue = strings.Cut(asciiLower(rest), ":")
			return name, value, hasValue, true
		}
	}
	return "", "", false, false
}

func isFlagPrefix(flag, full string, minLen int) bool {
	return len(flag) >= minLen && strings.HasPrefix(full, flag)
}

func isPidList(s string) bool {
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" || !allDigits(part) || strings.Trim(part, "0") == "" {
			return false
		}
	}
	return true
}

func isNetTCPPortQuery(words []string) bool {
	if len(words) == 0 || winBasename(words[0]) != "get-nettcpconnection" {
		return false
	}
	for i := 1; i < len(words); i++ {
		name, value, hasValue, ok := winFlag(words[i])
		if !ok || !isFlagPrefix(name, "localport", 5) {
			continue
		}
		if !hasValue && i+1 < len(words) {
			value = words[i+1]
		}
		return isPidList(value)
	}
	return false
}

func isLiteralProcessID(filter string) bool {
	l := asciiLower(strings.Trim(strings.TrimSpace(filter), `"'`))
	if _, after, ok := strings.Cut(l, " where "); ok {
		l = after
	}
	lhs, rhs, ok := strings.Cut(l, "=")
	lhs, rhs = strings.TrimSpace(lhs), strings.Trim(strings.TrimSpace(rhs), `"'`)
	return ok && (lhs == "processid" || lhs == "handle") && rhs != "" && allDigits(rhs)
}

func hasLiteralProcessID(args []string) bool {
	for i, a := range args {
		name, _, _, ok := winFlag(a)
		if ok && (isFlagPrefix(name, "filter", 2) || isFlagPrefix(name, "query", 1)) && i+1 < len(args) {
			return isLiteralProcessID(args[i+1])
		}
	}
	return false
}

func checkWindowsScript(text string, depth int, c *ctx) Verdict {
	ps := c.mode == ModePowerShell
	s := parseWindows(text, ps)
	if s.unclosed {
		c.note("指令解析失敗（引號沒有閉合），那一段起不判斷、放行")
	}
	for _, sub := range s.subs {
		if v := checkDepth(sub, depth+1, c); v.Denied {
			return v
		}
	}
	if s.methodKill {
		return winDeny(".Kill()／.Terminate()：不允許透過行程物件殺行程")
	}
	for _, cmd := range s.cmds {
		words := winStrip(cmd.words)
		if len(words) == 0 {
			continue
		}
		if ps {
			if v, handled := s.checkCmdlet(words, cmd, c); handled {
				if v.Denied {
					return v
				}
				continue
			}
		}
		if v, handled := checkWindowsProgramIn(&s, words, cmd.dollar, depth, c); handled {
			if v.Denied {
				return v
			}
			continue
		}
		prev := c.mode
		c.mode = ModeWindowsBash
		v := checkSimple(&simple{words: words}, depth, c)
		c.mode = prev
		if v.Denied {
			return v
		}
	}
	return allow
}

func (s *winScript) checkCmdlet(words []string, cmd winCmd, c *ctx) (Verdict, bool) {
	name, args := winBasename(words[0]), words[1:]
	switch name {
	case "stop-process", "spps", "kill":
		return s.checkStopProcess(name, args, cmd), true
	case "remove-ciminstance", "rcim", "remove-wmiobject", "rwmi":
		if cmd.input.processQuery || strings.Contains(asciiLower(strings.Join(args, " ")), "win32_process") && !hasLiteralProcessID(args) {
			return winDeny(name + "：不允許透過 CIM/WMI 批次終止行程"), true
		}
		return allow, true
	case "invoke-cimmethod", "icim", "invoke-wmimethod", "iwmi":
		terminates := slices.ContainsFunc(args, func(a string) bool {
			_, value, _, _ := winFlag(a)
			return strings.EqualFold(a, "terminate") || value == "terminate"
		})
		if terminates && !hasLiteralProcessID(args) && !cmd.input.literalProcessIDQuery {
			return winDeny(name + " Terminate：不允許透過 CIM/WMI 批次終止行程"), true
		}
		return allow, true
	case "foreach-object", "%", "foreach":
		if cmd.input.stages > 0 && slices.ContainsFunc(args, func(a string) bool {
			_, value, _, ok := winFlag(a)
			return isKillName(a) || ok && isKillName(value)
		}) {
			return winDeny(name + " Kill：不允許透過行程物件殺行程"), true
		}
		return allow, true
	}
	return allow, false
}

func (s *winScript) checkStopProcess(cmdName string, args []string, cmd winCmd) Verdict {
	piped := cmd.input.stages > 0
	var targets []string
	add := func(list string) {
		targets = append(targets, strings.FieldsFunc(list, func(r rune) bool { return r == ',' })...)
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if len(a) < 2 || a[0] != '-' {
			add(a)
			continue
		}
		name, value, hasValue, _ := winFlag(a)
		switch {
		case isFlagPrefix(name, "name", 1) || isFlagPrefix(name, "processname", 3):
			return winDeny(cmdName + " -Name：不允許依行程名稱殺行程")
		case isFlagPrefix(name, "inputobject", 2):
			return winDeny(cmdName + " -InputObject：不允許傳入行程物件批次殺行程")
		case name == "id":
			if !hasValue && i+1 < len(args) {
				i++
				value = args[i]
			}
			add(value)
		case !hasValue && slices.Contains([]string{"erroraction", "ea", "warningaction", "wa", "informationaction", "outvariable", "errorvariable"}, name):
			i++
		}
	}
	if piped && !cmd.input.fromPort(true) {
		return winDeny("管線 " + cmdName + "：不可把行程物件接進 " + cmdName)
	}
	if !piped && len(targets) == 0 {
		return winDeny(cmdName + "：缺少明確的數字 PID")
	}
	for _, t := range targets {
		if !isPidList(t) && !s.isPortOwner(t) && !(cmd.dollar.fromPort(false) && isOwningProcessVar(t)) {
			return winDeny(fmt.Sprintf("%s：目標不是數字 PID", cmdName))
		}
	}
	return allow
}

func isOwningProcessVar(s string) bool {
	return strings.EqualFold(s, "$_.OwningProcess") || strings.EqualFold(s, "$PSItem.OwningProcess")
}

func checkWindowsProgram(words []string, depth int, c *ctx) (Verdict, bool) {
	w, ok := unwrapWrappers(words)
	if !ok || len(w) == 0 {
		return allow, false
	}
	return checkWindowsProgramIn(&winScript{}, w, pipeInfo{}, depth, c)
}

var windowsPrograms = []string{"taskkill", "tskill", "wmic", "powershell", "pwsh", "cmd"}

func checkWindowsProgramIn(s *winScript, words []string, dollar pipeInfo, depth int, c *ctx) (Verdict, bool) {
	name, args := winBasename(words[0]), words[1:]
	switch name {
	case "taskkill":
		return s.checkTaskkill(args, dollar), true
	case "tskill":
		return winDeny("tskill：不允許用 tskill 殺行程"), true
	case "wmic":
		return checkWMIC(args), true
	case "powershell", "pwsh":
		return checkPowerShellArgs(args, depth, c), true
	case "cmd":
		for i, a := range args {
			if flag, _, _, ok := winFlag(a); ok && (flag == "c" || flag == "k") {
				return checkAs(modeCmdShell, strings.Join(args[i+1:], " "), depth, c), true
			}
		}
		return allow, true
	case "start", "start-process", "saps":
		parts := strings.FieldsFunc(strings.Join(args, " "), func(r rune) bool { return r == ' ' || r == ',' })
		for i, p := range parts {
			if slices.Contains(windowsPrograms, winBasename(p)) {
				rest := slices.DeleteFunc(parts[i:], func(a string) bool {
					flag, _, _, ok := winFlag(a)
					return ok && (isFlagPrefix(flag, "argumentlist", 1) || isFlagPrefix(flag, "filepath", 2))
				})
				return checkWindowsProgramIn(s, rest, dollar, depth, c)
			}
		}
		return allow, true
	}
	return allow, false
}

func checkAs(mode Mode, text string, depth int, c *ctx) Verdict {
	prev := c.mode
	c.mode = mode
	v := checkDepth(text, depth+1, c)
	c.mode = prev
	return v
}

func (s *winScript) checkTaskkill(args []string, dollar pipeInfo) Verdict {
	hasPID := false
	for i := 0; i < len(args); i++ {
		name, value, hasValue, ok := winFlag(args[i])
		switch {
		case ok && (name == "?" || name == "help"):
			return allow
		case strings.ContainsAny(args[i], "*?"):
			return winDeny("taskkill：不允許使用萬用字元比對行程")
		case ok && name == "im":
			return winDeny("taskkill /IM：不允許依映像名稱殺行程")
		case ok && name == "fi":
			return winDeny("taskkill /FI：不允許依篩選條件批次殺行程")
		case ok && name == "pid":
			if !hasValue && i+1 < len(args) {
				i++
				value = args[i]
			}
			if !isPidList(value) && !s.isPortOwner(value) && !(dollar.fromPort(false) && isOwningProcessVar(value)) {
				return winDeny("taskkill /PID：目標不是數字 PID")
			}
			hasPID = true
		}
	}
	if len(args) > 0 && !hasPID {
		return winDeny("taskkill：必須明確指定數字 /PID")
	}
	return allow
}

func checkWMIC(args []string) Verdict {
	isProcess, literal, kills := false, false, false
	for i := 0; i < len(args); i++ {
		switch l := asciiLower(args[i]); {
		case l == "process" || l == "win32_process":
			isProcess = true
		case l == "where" && i+1 < len(args):
			i++
			literal = isLiteralProcessID(args[i])
		case l == "delete" || l == "terminate":
			kills = true
		}
	}
	if isProcess && kills && !literal {
		return winDeny("wmic process：不允許用 wmic 批次終止行程")
	}
	return allow
}

func decodeUTF16LEBase64(b64 string) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(b64)
	}
	if err != nil || len(raw) == 0 || len(raw)%2 != 0 {
		return "", false
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	return string(utf16.Decode(units)), true
}

func checkPowerShellArgs(args []string, depth int, c *ctx) Verdict {
	for i := 0; i < len(args); i++ {
		flag, _, _, ok := winFlag(args[i])
		switch {
		case !ok:
			return checkAs(ModePowerShell, strings.Join(args[i:], " "), depth, c)
		case flag == "e" || flag == "ec" || isFlagPrefix(flag, "encodedcommand", 2):
			if i+1 < len(args) {
				if decoded, ok := decodeUTF16LEBase64(args[i+1]); ok {
					return checkAs(ModePowerShell, decoded, depth, c)
				}
			}
			return allow
		case isFlagPrefix(flag, "command", 1):
			return checkAs(ModePowerShell, strings.Join(args[i+1:], " "), depth, c)
		case isFlagPrefix(flag, "file", 1):
			return allow
		case flag == "ep" || flag == "w" || flag == "wd" ||
			isFlagPrefix(flag, "executionpolicy", 2) || isFlagPrefix(flag, "windowstyle", 1) ||
			isFlagPrefix(flag, "outputformat", 1) || isFlagPrefix(flag, "inputformat", 1) ||
			isFlagPrefix(flag, "workingdirectory", 2) || isFlagPrefix(flag, "settingsfile", 2) ||
			isFlagPrefix(flag, "configurationname", 4):
			i++
		}
	}
	return allow
}
