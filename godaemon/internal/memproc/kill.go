package memproc

import (
	"fmt"
	"strings"
)

const (
	DenyNotInTree  = "not_in_tree"
	DenyHerdr      = "herdr"
	DenyDaemon     = "daemon"
	DenyBot        = "bot"
	DenyPIDChanged = "pid_changed"
)

type KillDenial struct {
	Kind  string
	BotID string
}

type KillResult struct {
	Host       string  `json:"host"`
	PID        int32   `json:"pid"`
	Signal     string  `json:"signal"`
	Exe        string  `json:"exe"`
	FreedBytes uint64  `json:"freed_bytes"`
	Skipped    []int32 `json:"skipped_pids"`
}

type killMember struct {
	pid     int32
	started string
}

type killTarget struct {
	pid     int32
	exe     string
	freed   uint64
	set     []killMember
	started string
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func screenKill(out string, pid int32, daemonExes []string) (*killTarget, *KillDenial, error) {
	procs, raws := scan(out, daemonExes)
	byPID := map[int32]int{}
	for i, p := range procs {
		byPID[p.PID] = i
	}
	ownerOfPID := map[int32]rawProc{}
	var raw *rawProc
	for i := range raws {
		ownerOfPID[procs[raws[i].pIndex].PID] = raws[i]
		if procs[raws[i].pIndex].PID == pid {
			raw = &raws[i]
		}
	}
	if raw == nil {
		return nil, &KillDenial{Kind: DenyNotInTree}, nil
	}
	children := childIndex(procs)
	var set []int32
	stack := []int32{pid}
	seen := map[int32]bool{}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		if _, ok := byPID[cur]; ok {
			set = append(set, cur)
		}
		stack = append(stack, children[cur]...)
	}
	for _, m := range set {
		r, ok := ownerOfPID[m]
		if !ok {
			continue
		}
		switch r.owner {
		case "herdr":
			return nil, &KillDenial{Kind: DenyHerdr}, nil
		case "daemon":
			return nil, &KillDenial{Kind: DenyDaemon}, nil
		case "bot":
			return nil, &KillDenial{Kind: DenyBot, BotID: r.botID}, nil
		}
	}
	_, envSection := splitSections(out)
	if _, ok := parseEnv(envSection)[pid]; !ok {
		return nil, nil, fmt.Errorf("讀不到 pid %d 的環境變數，判不出它是不是 bot 的行程，不送訊號", pid)
	}
	starts := parseStart(startSection(out))
	started, ok := starts[pid]
	if !ok {
		return nil, nil, fmt.Errorf("讀不到 pid %d 的起始時間，確認不了送訊號時還是同一顆行程，不送", pid)
	}
	var members []killMember
	for _, m := range set {
		if st, ok := starts[m]; ok {
			members = append(members, killMember{pid: m, started: st})
		}
	}
	for i, j := 0, len(members)-1; i < j; i, j = i+1, j-1 {
		members[i], members[j] = members[j], members[i]
	}
	return &killTarget{
		pid:     pid,
		exe:     exeName(procs[raw.pIndex].Argv),
		freed:   raw.subtreeBytes,
		set:     members,
		started: started,
	}, nil, nil
}

func killScript(t *killTarget, sig string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "s=$(ps -o lstart= -p %d 2>/dev/null | tr -s ' ' | sed -e 's/^ *//' -e 's/ *$//')\n", t.pid)
	fmt.Fprintf(&b, "[ \"$s\" = %s ] || { printf 'AM_PID_CHANGED\\n'; exit 0; }\n", shQuote(t.started))
	b.WriteString("ok=\n")
	b.WriteString("chk() { s=$(ps -o lstart= -p \"$1\" 2>/dev/null | tr -s ' ' | sed -e 's/^ *//' -e 's/ *$//'); [ \"$s\" = \"$2\" ] && ok=\"$ok $1\"; }\n")
	for _, m := range t.set {
		fmt.Fprintf(&b, "chk %d %s\n", m.pid, shQuote(m.started))
	}
	b.WriteString("if [ -n \"$ok\" ]; then\n")
	b.WriteString("kill -STOP $ok 2>/dev/null\n")
	fmt.Fprintf(&b, "kill -%s $ok 2>/dev/null\n", sig)
	b.WriteString("kill -CONT $ok 2>/dev/null\n")
	b.WriteString("fi\n")
	b.WriteString("printf 'AM_KILLED%s\\n' \"$ok\"\n")
	b.WriteString("exit 0\n")
	return b.String()
}

func parseKillOutput(stdout string, pid int32, t *killTarget) (*KillResult, *KillDenial, error) {
	var killedLine string
	found := false
	for _, l := range lines(stdout) {
		l = strings.TrimSpace(l)
		if l == "AM_PID_CHANGED" {
			return nil, &KillDenial{Kind: DenyPIDChanged}, nil
		}
		if !found && strings.HasPrefix(l, "AM_KILLED") {
			killedLine = l
			found = true
		}
	}
	if !found {
		return nil, nil, fmt.Errorf("kill 沒有回報結果，不確定送出去沒有：%s", strings.TrimSpace(stdout))
	}
	var killed []int32
	for _, f := range strings.Fields(killedLine[len("AM_KILLED"):]) {
		if v, err := parseI32(f); err == nil {
			killed = append(killed, v)
		}
	}
	if !containsPID(killed, pid) {
		return nil, &KillDenial{Kind: DenyPIDChanged}, nil
	}
	var skipped []int32
	for _, m := range t.set {
		if !containsPID(killed, m.pid) {
			skipped = append(skipped, m.pid)
		}
	}
	return &KillResult{Exe: t.exe, FreedBytes: t.freed, Skipped: skipped}, nil, nil
}

func containsPID(list []int32, pid int32) bool {
	for _, x := range list {
		if x == pid {
			return true
		}
	}
	return false
}
