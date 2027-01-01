package killguard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

type Verdict struct {
	Denied bool
	Reason string
}

var allow = Verdict{}

const maxDepth = 4

const PKILLDeny = "擋下 pkill：pkill 一律不准用（不論 -f、-P、-x 或比對字串；窄的比對也會命中自己的 shell、或別的 agent）。" +
	"正確做法：啟動時把 PID 記下來（`cmd & echo $!`，或 `$!` 緊接著用），收尾時 `kill $!` 或 `kill <PID>`；dev server 用 port：`lsof -ti :PORT | xargs kill`。"

const KILLALLDeny = "擋下 killall：killall 一律不准用（會殺掉同名的全部行程，包含其他 agent）。" +
	"正確做法：啟動時把 PID 記下來（`cmd & echo $!`），收尾時 `kill <PID>`；dev server 用 port：`lsof -ti :PORT | xargs kill`。"

const HowTo = "只殺自己記下的 PID 或 port：`lsof -ti :PORT | xargs kill`，或 `kill <自己啟動時記下的 PID>`。不要用 pkill／killall 比對寬鬆的字串。"

type ctx struct {
	notes                 []string
	lenientKillTargets    bool
	allowOwningProcessVar bool
}

func (c *ctx) note(s string) {
	if len(c.notes) < 16 {
		c.notes = append(c.notes, s)
	}
}

func CheckCommand(cmd string) Verdict {
	v, _ := CheckCommandLogged(cmd)
	return v
}

func CheckCommandLogged(cmd string) (Verdict, []string) {
	c := &ctx{}
	v := checkDepth(cmd, 0, c)
	return v, c.notes
}

func lsofPortOnly(args []string) bool {
	t, ports := false, 0
	i := 0
	for i < len(args) {
		a := args[i]
		i++
		if !strings.HasPrefix(a, "-") {
			return false
		}
		cluster := a[1:]
		if cluster == "" || strings.HasPrefix(cluster, "-") {
			return false
		}
	chars:
		for k, ch := range cluster {
			switch ch {
			case 't':
				t = true
			case 'n', 'P', 'a':
			case 'i':
				rest := cluster[k+1:]
				spec := rest
				if rest == "" {
					if i < len(args) {
						spec = args[i]
					} else {
						spec = ""
					}
					i++
				}
				if !isPortSpec(spec) {
					return false
				}
				ports++
				break chars
			default:
				return false
			}
		}
	}
	return t && ports > 0
}

func isPortSpec(s string) bool {
	idx := strings.LastIndex(s, ":")
	if idx < 0 {
		return false
	}
	host, port := s[:idx], s[idx+1:]
	if port == "" || !allDigits(port) {
		return false
	}
	for _, c := range host {
		if !(isASCIIAlnum(c) || strings.ContainsRune("@.-[]", c)) {
			return false
		}
	}
	return true
}

func checkXargsKill(cmds []simple) Verdict {
	for i, s := range cmds {
		w, ok := unwrapWrappers(s.words)
		if !ok || len(w) == 0 {
			continue
		}
		head := w[0]
		isXargs := false
		for _, x := range s.words {
			if !isAssignment(x) {
				isXargs = basename(x) == "xargs"
				break
			}
		}
		if !(isXargs && basename(head) == "kill") {
			continue
		}
		fromLsof := false
		if i > 0 {
			if pw, ok := unwrapWrappers(cmds[i-1].words); ok && len(pw) > 0 {
				fromLsof = basename(pw[0]) == "lsof" && lsofPortOnly(pw[1:])
			}
		}
		if !fromLsof {
			return Verdict{Denied: true, Reason: "擋下 kill：`xargs kill` 的 PID 只准來自 `lsof -ti :PORT`（`lsof -ti :PORT | xargs kill`）；pgrep、ps 等比對出來的 PID 一律不准。" + HowTo}
		}
	}
	return allow
}

func checkDepth(cmd string, depth int, c *ctx) Verdict {
	if depth > maxDepth {
		c.note("指令巢狀（$()／bash -c／eval）超過上限，放行")
		return allow
	}
	script := parseShell(cmd)
	for _, n := range script.notes {
		c.note(n)
	}
	for _, sub := range script.subs {
		if v := checkDepth(sub, depth+1, c); v.Denied {
			return v
		}
	}
	if v := checkXargsKill(script.cmds); v.Denied {
		return v
	}
	for i := range script.cmds {
		if v, handled := checkWindows(script.cmds, i, script.subs, depth, c); handled {
			if v.Denied {
				return v
			}
			continue
		}
		if v := checkSimple(&script.cmds[i], depth, c); v.Denied {
			return v
		}
	}
	return allow
}

func isShell(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "dash", "ksh":
		return true
	}
	return false
}

func checkSimple(s *simple, depth int, c *ctx) Verdict {
	w, ok := unwrapWrappers(s.words)
	if !ok {
		c.note("`env -S` 展開次數超過上限，放行")
		return allow
	}
	if len(w) == 0 {
		return allow
	}
	head := w[0]
	args := w[1:]
	name := basename(head)
	var shell *shellOpts
	var verdict Verdict
	switch {
	case name == "kill":
		verdict = checkKill(args, c.lenientKillTargets)
	case name == "pkill":
		verdict = Verdict{Denied: true, Reason: PKILLDeny}
	case name == "killall":
		verdict = Verdict{Denied: true, Reason: KILLALLDeny}
	case isShell(name):
		o := shellOptsOf(args)
		switch {
		case o.noexec:
			verdict = allow
		case o.command >= 0 && o.command < len(args):
			verdict = checkDepth(args[o.command], depth+1, c)
		}
		shell = &o
	case name == "eval":
		verdict = checkDepth(strings.Join(args, " "), depth+1, c)
	case name == "trap":
		if script, ok := trapScriptArg(args); ok {
			verdict = c.inWrapper(func() Verdict { return checkDepth(script, depth+1, c) })
		}
	case name == "find":
		verdict = c.inWrapper(func() Verdict { return checkFindExec(args, depth, c) })
	case name == "watch":
		if inner, ok := watchInnerCommand(args); ok {
			verdict = c.inWrapper(func() Verdict { return checkDepth(inner, depth+1, c) })
		}
	case name == "ssh":
		if inner, ok := sshRemoteCommand(args); ok {
			verdict = c.inWrapper(func() Verdict { return checkDepth(inner, depth+1, c) })
		}
	}
	if verdict.Denied {
		return verdict
	}
	for _, doc := range s.docs {
		asScript := shell != nil && !shell.noexec && shell.command < 0 && (shell.stdinScript || shell.positional >= len(args))
		var v Verdict
		switch {
		case asScript:
			v = checkDepth(doc.body, depth+1, c)
		case doc.expands:
			for _, sub := range docSubs(doc.body) {
				if vv := checkDepth(sub, depth+1, c); vv.Denied {
					v = vv
					break
				}
			}
		}
		if v.Denied {
			return v
		}
	}
	return allow
}

func (c *ctx) inWrapper(fn func() Verdict) Verdict {
	prev := c.lenientKillTargets
	c.lenientKillTargets = true
	v := fn()
	c.lenientKillTargets = prev
	return v
}

func trapScriptArg(args []string) (string, bool) {
	for _, a := range args {
		switch {
		case a == "-p" || a == "-l":
			return "", false
		case a == "--" || (strings.HasPrefix(a, "-") && len(a) > 1):
			continue
		}
		if strings.HasPrefix(a, "$") {
			return "", false
		}
		return a, true
	}
	return "", false
}

func checkFindExec(args []string, depth int, c *ctx) Verdict {
	budget := 2048
	for i, a := range args {
		if a != "-exec" && a != "-execdir" {
			continue
		}
		var inner []string
		terminated := false
		for _, w := range args[i+1:] {
			budget--
			if budget < 0 {
				return allow
			}
			if w == ";" || w == "+" {
				terminated = true
				break
			}
			inner = append(inner, w)
		}
		if !terminated || len(inner) == 0 {
			continue
		}
		if strings.HasPrefix(inner[0], "$") {
			continue
		}
		if v := checkDepth(quoteJoin(inner), depth+1, c); v.Denied {
			return v
		}
	}
	return allow
}

var watchValuedOpts = map[string]bool{"-n": true, "--interval": true, "-q": true, "--equexit": true}

func quoteJoin(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

func advanceCluster(args []string, i int, valued map[string]bool, valuedChars string) int {
	a := args[i]
	if valued[a] {
		return min(i+2, len(args))
	}
	if strings.HasPrefix(a, "--") || len(a) < 3 {
		return i + 1
	}
	rest := a[1:]
	for j, ch := range rest {
		if strings.ContainsRune(valuedChars, ch) {
			if j < len(rest)-1 {
				return i + 1
			}
			return min(i+2, len(args))
		}
	}
	return i + 1
}

func watchInnerCommand(args []string) (string, bool) {
	direct := false
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || len(a) < 2 {
			break
		}
		if a == "-x" || a == "--exec" {
			direct = true
		} else if !strings.HasPrefix(a, "--") {
			for _, ch := range a[1:] {
				if ch == 'n' || ch == 'q' {
					break
				}
				if ch == 'x' {
					direct = true
				}
			}
		}
		i = advanceCluster(args, i, watchValuedOpts, "nq")
	}
	if i >= len(args) {
		return "", false
	}
	if strings.HasPrefix(args[i], "$") {
		return "", false
	}
	if direct {
		return quoteJoin(args[i:]), true
	}
	return strings.Join(args[i:], " "), true
}

var sshValuedOpts = map[string]bool{
	"-p": true, "-i": true, "-o": true, "-l": true, "-F": true, "-J": true,
	"-L": true, "-R": true, "-D": true, "-W": true, "-b": true, "-c": true,
	"-m": true, "-E": true, "-e": true, "-I": true, "-B": true,
	"-S": true, "-O": true, "-Q": true, "-w": true,
}

const sshValuedChars = "piolFJLRDWbcmEeIBSOQw"

func sshRemoteCommand(args []string) (string, bool) {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if strings.HasPrefix(a, "--") {
			return "", false
		}
		if !strings.HasPrefix(a, "-") || len(a) < 2 {
			break
		}
		i = advanceCluster(args, i, sshValuedOpts, sshValuedChars)
	}
	if i >= len(args) {
		return "", false
	}
	if strings.HasPrefix(args[i], "$") {
		return "", false
	}
	i++
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || len(a) < 2 {
			break
		}
		i = advanceCluster(args, i, sshValuedOpts, sshValuedChars)
	}
	if i >= len(args) {
		return "", false
	}
	if strings.HasPrefix(args[i], "$") {
		return "", false
	}
	return strings.Join(args[i:], " "), true
}

type shellOpts struct {
	noexec      bool
	command     int
	stdinScript bool
	positional  int
}

const shellFlags = "abefhikmnprstuvxBCDEHIJLPTclsX"

var shellLongFlags = []string{"posix", "noediting", "noprofile", "norc", "restricted", "verbose", "login", "debugger", "dump-strings", "dump-po-strings", "help", "version"}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func normOpt(s string) string {
	return strings.ReplaceAll(asciiLower(s), "_", "")
}

func shellOptsOf(args []string) shellOpts {
	o := shellOpts{command: -1, positional: len(args)}
	noexec, c := false, false
	i := 0
	unsure, cancel := false, false
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		on := strings.HasPrefix(a, "-")
		if !(on || strings.HasPrefix(a, "+")) || len(a) < 2 {
			break
		}
		if strings.HasPrefix(a, "--") {
			long := a[2:]
			switch {
			case long == "rcfile" || long == "init-file":
				i += 2
			case contains(shellLongFlags, long):
				i++
			default:
				unsure = true
				i++
			}
			continue
		}
		consumed := 1
		for _, ch := range a[1:] {
			switch ch {
			case 'n':
				noexec = on
			case 'c':
				c = on
			case 's':
				o.stdinScript = on
			case 'o':
				if i+consumed < len(args) && normOpt(args[i+consumed]) == "noexec" {
					noexec = on
				} else {
					cancel = true
				}
				consumed++
			case 'O':
				if i+consumed < len(args) && normOpt(args[i+consumed]) == "exec" {
					cancel = true
				}
				consumed++
			default:
				if !strings.ContainsRune(shellFlags, ch) {
					unsure = true
				}
			}
		}
		i += consumed
	}
	o.positional = min(i, len(args))
	if c {
		if i < len(args) {
			o.command = i
			o.positional = i + 1
		} else {
			o.command = -1
		}
	}
	if unsure {
		o.command = -1
		for p, a := range args {
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") {
				if p+1 < len(args) {
					o.command = p + 1
				}
				break
			}
		}
		o.positional = len(args)
		for p, a := range args {
			if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
				o.positional = p
				break
			}
		}
	}
	o.noexec = noexec && !unsure && !cancel
	return o
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func basename(p string) string {
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

func isAssignment(w string) bool {
	idx := strings.IndexByte(w, '=')
	if idx < 0 {
		return false
	}
	name := w[:idx]
	if name == "" || (name[0] >= '0' && name[0] <= '9') {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(isASCIIAlnumByte(c) || c == '_') {
			return false
		}
	}
	return true
}

func envSplitString(rest []string) (string, int, bool) {
	if len(rest) == 0 {
		return "", 0, false
	}
	a := rest[0]
	if v, ok := strings.CutPrefix(a, "--split-string="); ok {
		return v, 1, true
	}
	if a == "--split-string" {
		if len(rest) > 1 {
			return rest[1], 2, true
		}
		return "", 0, false
	}
	if !strings.HasPrefix(a, "-") {
		return "", 0, false
	}
	cluster := a[1:]
	if strings.HasPrefix(cluster, "-") {
		return "", 0, false
	}
	k := strings.IndexByte(cluster, 'S')
	if k < 0 {
		return "", 0, false
	}
	for _, c := range cluster[:k] {
		if !strings.ContainsRune("i0v", c) {
			return "", 0, false
		}
	}
	tail := cluster[k+1:]
	if tail == "" {
		if len(rest) > 1 {
			return rest[1], 2, true
		}
		return "", 0, false
	}
	return tail, 1, true
}

const maxEnvSExpansions = 16

func unwrapWrappers(words []string) ([]string, bool) {
	var n int
	return unwrapBudgeted(words, &n)
}

func unwrapBudgeted(words []string, expansions *int) ([]string, bool) {
	w := words
	for {
		if len(w) == 0 {
			return []string{}, true
		}
		head := w[0]
		if isAssignment(head) || contains([]string{"!", "{", "then", "do", "else", "elif", "if", "while", "until"}, head) {
			w = w[1:]
			continue
		}
		name := basename(head)
		var valued []string
		switch name {
		case "sudo", "doas":
			valued = []string{"-u", "-g", "-h", "-p", "-C", "-D", "-R", "-T", "-U"}
		case "env":
			valued = []string{"-u", "-C", "--unset", "--chdir"}
		case "nice":
			valued = []string{"-n"}
		case "ionice":
			valued = []string{"-c", "-n", "-p"}
		case "timeout":
			valued = []string{"-s", "-k"}
		case "xargs":
			valued = []string{"-n", "-I", "-P", "-L", "-d", "-E", "-s", "-a", "-J"}
		case "command", "exec", "builtin", "nohup", "time", "setsid", "stdbuf":
		default:
			return append([]string{}, w...), true
		}
		i := 1
		for i < len(w) {
			a := w[i]
			if a == "--" {
				i++
				break
			}
			if name == "env" {
				if val, used, ok := envSplitString(w[i:]); ok {
					*expansions++
					if *expansions > maxEnvSExpansions {
						return nil, false
					}
					var nw []string
					if sc := parseShell(val).cmds; len(sc) > 0 {
						nw = append(nw, sc[0].words...)
					}
					nw = append(nw, w[i+used:]...)
					return unwrapBudgeted(nw, expansions)
				}
			}
			if contains(valued, a) {
				i += 2
			} else if (strings.HasPrefix(a, "-") && len(a) > 1) || (name == "env" && isAssignment(a)) {
				i++
			} else {
				break
			}
		}
		if name == "timeout" && i < len(w) {
			i++
		}
		if i >= len(w) {
			return []string{}, true
		}
		w = w[i:]
	}
}

type doc struct {
	body    string
	expands bool
}

type simple struct {
	words []string
	docs  []doc
	sep   rune
	call  bool
}

type script struct {
	cmds  []simple
	subs  []string
	notes []string
}

type pendingDoc struct {
	delim     string
	stripTabs bool
	expands   bool
	owner     int
}

const hereString = "\u0002<<<"

const subPlaceholder = "$(..)"

type mode int

const (
	modeCmd mode = iota
	modeSq
	modeDq
)

func dollarParen(chars []rune, i int) (string, int, bool) {
	st := []mode{modeCmd}
	j := i + 2
	for j < len(chars) {
		c := chars[j]
		top := st[len(st)-1]
		switch top {
		case modeSq:
			if c == '\'' {
				st = st[:len(st)-1]
			}
		case modeDq:
			switch {
			case c == '"':
				st = st[:len(st)-1]
			case c == '\\':
				j++
			case c == '$' && j+1 < len(chars) && chars[j+1] == '(':
				st = append(st, modeCmd)
				j++
			}
		case modeCmd:
			switch {
			case c == '\'':
				st = append(st, modeSq)
			case c == '"':
				st = append(st, modeDq)
			case c == '\\':
				j++
			case c == '$' && j+1 < len(chars) && chars[j+1] == '(':
				st = append(st, modeCmd)
				j++
			case c == '(':
				st = append(st, modeCmd)
			case c == ')':
				st = st[:len(st)-1]
			case c == '`':
				_, next, ok := backtick(chars, j)
				if !ok {
					return "", 0, false
				}
				j = next - 1
			}
		}
		j++
		if len(st) == 0 {
			return string(chars[i+2 : j-1]), j, true
		}
	}
	return "", 0, false
}

func backtick(chars []rune, i int) (string, int, bool) {
	j := i + 1
	for j < len(chars) {
		switch chars[j] {
		case '\\':
			j++
		case '`':
			return string(chars[i+1 : j]), j + 1, true
		}
		j++
	}
	return "", 0, false
}

func docSubs(body string) []string {
	chars := []rune(body)
	var out []string
	i := 0
loop:
	for i < len(chars) {
		switch {
		case chars[i] == '\\':
			i++
		case chars[i] == '$' && i+1 < len(chars) && chars[i+1] == '(':
			t, next, ok := dollarParen(chars, i)
			if !ok {
				break loop
			}
			out = append(out, t)
			i = next
			continue
		case chars[i] == '`':
			t, next, ok := backtick(chars, i)
			if !ok {
				break loop
			}
			out = append(out, t)
			i = next
			continue
		}
		i++
	}
	return out
}

func heredocDelim(chars []rune, j int) (string, bool, bool, int, bool) {
	strip := j < len(chars) && chars[j] == '-'
	if strip {
		j++
	}
	for j < len(chars) && (chars[j] == ' ' || chars[j] == '\t') {
		j++
	}
	var d strings.Builder
	quoted := false
loop:
	for j < len(chars) {
		c := chars[j]
		switch c {
		case '\'', '"':
			quoted = true
			j++
			for j < len(chars) && chars[j] != c {
				d.WriteRune(chars[j])
				j++
			}
			j++
		case '\\':
			quoted = true
			j++
			if j < len(chars) {
				d.WriteRune(chars[j])
				j++
			}
		case ' ', '\t', '\n', ';', '&', '|', '(', ')', '<', '>':
			break loop
		default:
			d.WriteRune(c)
			j++
		}
	}
	if d.Len() == 0 {
		return "", false, false, 0, false
	}
	return d.String(), strip, quoted, min(j, len(chars)), true
}

func consumeDocs(chars []rune, pos int, pending *[]pendingDoc, cmds []simple) int {
	for _, p := range *pending {
		var body strings.Builder
		for pos < len(chars) {
			end := len(chars)
			for k := pos; k < len(chars); k++ {
				if chars[k] == '\n' {
					end = k
					break
				}
			}
			line := string(chars[pos:end])
			pos = min(end+1, len(chars))
			cmp := line
			if p.stripTabs {
				cmp = strings.TrimLeft(line, "\t")
			}
			if cmp == p.delim {
				break
			}
			body.WriteString(line)
			body.WriteByte('\n')
		}
		if p.owner < len(cmds) {
			cmds[p.owner].docs = append(cmds[p.owner].docs, doc{body: body.String(), expands: p.expands})
		}
	}
	*pending = nil
	return pos
}

func parseShell(cmd string) script {
	chars := []rune(cmd)
	var s script
	var raw []simple
	var subs []string
	var words []string
	var cur []rune
	has := false
	var pending []pendingDoc
	lineCmds, lineSubs := 0, 0
	var nextSep rune
	i := 0
	single, double := false, false
	failed := ""

	flushWord := func() {
		if has {
			words = append(words, string(cur))
			cur = nil
			has = false
		}
	}

scan:
	for i < len(chars) {
		c := chars[i]
		if !single && c == '$' && i+1 < len(chars) && chars[i+1] == '(' {
			text, next, ok := dollarParen(chars, i)
			if !ok {
				failed = "`$(` 的括號或引號不成對"
				break scan
			}
			subs = append(subs, text)
			cur = append(cur, []rune(subPlaceholder)...)
			has = true
			i = next
			continue
		}
		if !single && c == '`' {
			text, next, ok := backtick(chars, i)
			if !ok {
				failed = "反引號不成對"
				break scan
			}
			subs = append(subs, text)
			cur = append(cur, []rune(subPlaceholder)...)
			has = true
			i = next
			continue
		}
		switch {
		case single:
			if c == '\'' {
				single = false
			} else {
				cur = append(cur, c)
			}
		case double:
			switch {
			case c == '"':
				double = false
			case c == '\\' && i+1 < len(chars):
				next := chars[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
					i++
					cur = append(cur, next)
				} else {
					cur = append(cur, c)
				}
			default:
				cur = append(cur, c)
			}
		default:
			switch {
			case c == '\'':
				single = true
				has = true
			case c == '"':
				double = true
				has = true
			case c == '\\' && i+1 < len(chars):
				if len(cur) >= 2 && isASCIIAlpha(cur[0]) && cur[1] == ':' && chars[i+1] != ' ' && chars[i+1] != '\t' && chars[i+1] != '\r' && chars[i+1] != '\n' {
					cur = append(cur, c)
				} else {
					i++
					cur = append(cur, chars[i])
				}
				has = true
			case c == '#' && !has:
				for i < len(chars) && chars[i] != '\n' {
					i++
				}
				continue
			case c == ' ' || c == '\t' || c == '\r':
				flushWord()
			case c == '<' && i+1 < len(chars) && chars[i+1] == '<':
				flushWord()
				if i+2 < len(chars) && chars[i+2] == '<' {
					words = append(words, hereString)
					i += 3
					continue
				}
				if delim, strip, quoted, next, ok := heredocDelim(chars, i+2); ok {
					pending = append(pending, pendingDoc{delim: delim, stripTabs: strip, expands: !quoted, owner: len(raw)})
					i = next
					continue
				}
				cur = append(cur, c)
				has = true
			case c == '&' && ((len(cur) > 0 && (cur[len(cur)-1] == '>' || cur[len(cur)-1] == '<')) || (i+1 < len(chars) && chars[i+1] == '>')):
				cur = append(cur, c)
				has = true
			case c == ';' || c == '&' || c == '|' || c == '\n' || c == '(' || c == ')':
				called := c == '(' && has
				flushWord()
				if len(words) > 0 {
					raw = append(raw, simple{words: words, sep: nextSep, call: called})
					words = nil
					nextSep = c
				} else if c == '|' && nextSep == '|' {
					nextSep = ';'
				} else if c == '(' || c == ')' {
					nextSep = c
				}
				if c == '\n' {
					if len(pending) == 0 {
						i++
					} else {
						i = consumeDocs(chars, i+1, &pending, raw)
					}
					lineCmds, lineSubs = len(raw), len(subs)
					continue
				}
			default:
				cur = append(cur, c)
				has = true
			}
		}
		i++
	}
	if failed == "" && (single || double) {
		failed = "引號沒有閉合"
	}
	if failed != "" {
		raw = raw[:lineCmds]
		subs = subs[:lineSubs]
		words = nil
		s.notes = append(s.notes, fmt.Sprintf("指令解析失敗（%s），那一行起不判斷、放行", failed))
	} else {
		flushWord()
		if len(words) > 0 {
			raw = append(raw, simple{words: words, sep: nextSep})
		}
	}
	for _, sm := range raw {
		w, docs := stripRedirects(sm.words)
		all := append(append([]doc{}, sm.docs...), docs...)
		if len(w) > 0 {
			s.cmds = append(s.cmds, simple{words: w, docs: all, sep: sm.sep, call: sm.call})
		}
	}
	s.subs = subs
	return s
}

func stripRedirects(words []string) ([]string, []doc) {
	var out []string
	var docs []doc
	for it := 0; it < len(words); it++ {
		w := words[it]
		if w == hereString {
			if it+1 < len(words) {
				docs = append(docs, doc{body: words[it+1]})
				it++
			}
			continue
		}
		op := strings.TrimLeft(w, "0123456789")
		if strings.HasPrefix(op, ">") || strings.HasPrefix(op, "<") || strings.HasPrefix(op, "&>") {
			switch op {
			case ">", ">>", "<", "&>", "&>>", ">|":
				it++
			}
			continue
		}
		out = append(out, w)
	}
	return out, docs
}

func isSignalSpec(a string) bool {
	rest, ok := strings.CutPrefix(a, "-")
	if !ok {
		return false
	}
	rest = strings.TrimPrefix(rest, "SIG")
	if rest == "" {
		return false
	}
	allUpperOrDigit := true
	for _, c := range rest {
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			allUpperOrDigit = false
			break
		}
	}
	return allDigits(rest) || allUpperOrDigit
}

func isExplicitPid(t string) bool {
	return t == "$!" || t == "${!}" || (t != "" && allDigits(t))
}

func checkKill(args []string, lenient bool) Verdict {
	var targets []string
	signal, dashdash, sig0 := false, false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case dashdash:
			targets = append(targets, a)
		case a == "--":
			dashdash = true
		case a == "-l" || a == "-L" || a == "-t":
			return allow
		case (a == "-s" || a == "-n") && len(targets) == 0:
			signal = true
			sig0 = i+1 < len(args) && args[i+1] == "0"
			i++
		case !signal && len(targets) == 0 && isSignalSpec(a):
			signal = true
			sig0 = a == "-0"
		default:
			targets = append(targets, a)
		}
	}
	if sig0 {
		return allow
	}
	if len(args) == 1 && args[0] == "-1" {
		return Verdict{Denied: true, Reason: "擋下廣域 kill：`kill -1` 是 pid -1（這個使用者的所有行程）的寫法。" + HowTo}
	}
	for _, t := range targets {
		if t == "-1" || t == "0" {
			what := "-1（這個使用者的所有行程）"
			if t == "0" {
				what = "0（呼叫端整個行程群組，包含 agent 自己和上層的 shell）"
			}
			return Verdict{Denied: true, Reason: "擋下廣域 kill：目標是 pid " + what + "。" + HowTo}
		}
	}
	for _, t := range targets {
		if lenient && (strings.HasPrefix(t, "$") || strings.HasPrefix(t, "%")) {
			continue
		}
		if !isExplicitPid(t) {
			return Verdict{Denied: true, Reason: fmt.Sprintf("擋下 kill：目標 `%s` 不是數字 PID。只准 `kill <數字PID>`（多個也行）或 `kill $!`；要殺的行程請在啟動時就把 PID 記下來（`cmd & echo $!`）。%s", t, HowTo)}
		}
	}
	return allow
}

func CommandFromPayload(payload any) (string, bool) {
	obj, ok := payload.(map[string]any)
	if !ok {
		return "", false
	}
	var input any
	found := false
	for _, k := range []string{"tool_input", "toolInput", "input", "args", "toolCall", "tool_call"} {
		if v, ok := obj[k]; ok {
			input = v
			found = true
			break
		}
	}
	if !found {
		return "", false
	}
	return findCommand(input, 0)
}

func findCommand(v any, depth int) (string, bool) {
	if depth > 4 {
		return "", false
	}
	o, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	keys := sortedKeys(o)
	for _, k := range keys {
		switch strings.ToLower(k) {
		case "command", "commandline", "cmd":
			if s, ok := o[k].(string); ok {
				return s, true
			}
		}
	}
	for _, k := range keys {
		if s, ok := findCommand(o[k], depth+1); ok {
			return s, true
		}
	}
	return "", false
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func normEvent(s string) string {
	var b strings.Builder
	for _, c := range s {
		if isASCIIAlnum(c) {
			b.WriteRune(c)
		}
	}
	return asciiLower(b.String())
}

func eventIsPre(event string) bool {
	return normEvent(event) == "pretooluse"
}

func isPreToolUse(event string, payload any) bool {
	fromPayload := ""
	hasFromPayload := false
	if obj, ok := payload.(map[string]any); ok {
		for _, k := range []string{"hook_event_name", "hookEventName", "event"} {
			if s, ok := obj[k].(string); ok {
				fromPayload = s
				hasFromPayload = true
				break
			}
		}
	}
	return eventIsPre(event) || (hasFromPayload && eventIsPre(fromPayload))
}

func EventIsPreToolUse(event, stdinText string) bool {
	clean := trimBOM(stdinText)
	var payload any
	if err := json.Unmarshal([]byte(clean), &payload); err != nil {
		return eventIsPre(event)
	}
	return isPreToolUse(event, payload)
}

type GuardKind int

const (
	GuardNotPreToolUse GuardKind = iota
	GuardPass
	GuardDeny
)

type Guard struct {
	Kind     GuardKind
	Decision string
}

func trimBOM(s string) string {
	for strings.HasPrefix(s, "\uFEFF") {
		s = s[len("\uFEFF"):]
	}
	return s
}

func GuardLogged(provider, event, stdinText string, log func(string)) Guard {
	clean := trimBOM(stdinText)
	var payload any
	if err := json.Unmarshal([]byte(clean), &payload); err != nil {
		if eventIsPre(event) {
			log("PreToolUse payload 不是合法 JSON，放行")
			return Guard{Kind: GuardPass}
		}
		if strings.Contains(normEvent(stdinText), "pretooluse") {
			log("payload 不是合法 JSON（看起來是 PreToolUse，可能被截斷），放行")
		}
		return Guard{Kind: GuardNotPreToolUse}
	}
	if !isPreToolUse(event, payload) {
		return Guard{Kind: GuardNotPreToolUse}
	}
	command, ok := CommandFromPayload(payload)
	if !ok {
		return Guard{Kind: GuardPass}
	}
	verdict, notes, ok := checkSafely(command)
	if !ok {
		log("判斷時內部錯誤，放行")
		return Guard{Kind: GuardPass}
	}
	for _, n := range notes {
		log(n)
	}
	if !verdict.Denied {
		return Guard{Kind: GuardPass}
	}
	if provider == "agy" {
		return Guard{Kind: GuardDeny, Decision: encode(map[string]any{"decision": "deny", "reason": verdict.Reason})}
	}
	return Guard{Kind: GuardDeny, Decision: encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "deny",
			"permissionDecisionReason": verdict.Reason,
		},
	})}
}

func checkSafely(command string) (v Verdict, notes []string, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	v, notes = CheckCommandLogged(command)
	return v, notes, true
}

func encode(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(buf.String(), "\n")
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isASCIIAlnum(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func isASCIIAlnumByte(c byte) bool {
	return isASCIIAlnum(rune(c))
}
