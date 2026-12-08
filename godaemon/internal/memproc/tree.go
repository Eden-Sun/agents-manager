package memproc

import (
	"sort"
	"strconv"
	"strings"
)

const minSubtreeBytes uint64 = 8 * 1024 * 1024

var listedExes = []string{"claude", "codex", "grok", "agy", "node", "bash", "zsh", "sh", "fish"}

type Proc struct {
	PID    int32
	PPID   int32
	RSSKiB uint64
	Argv   string
}

type rawProc struct {
	pIndex       int
	paneID       string
	socketPath   string
	botID        string
	owner        string
	subtreeBytes uint64
	children     uint32
}

type MemProcess struct {
	PID          int32   `json:"pid"`
	PPID         int32   `json:"ppid"`
	RSSBytes     uint64  `json:"rss_bytes"`
	Exe          string  `json:"exe"`
	Argv         string  `json:"argv"`
	PaneID       *string `json:"pane_id"`
	SocketPath   *string `json:"socket_path"`
	BotID        *string `json:"bot_id"`
	BotName      *string `json:"bot_name"`
	ProjectID    *string `json:"project_id"`
	Owner        string  `json:"owner"`
	SubtreeBytes uint64  `json:"subtree_bytes"`
	Children     uint32  `json:"children"`
}

func parsePs(out string) []Proc {
	var v []Proc
	for _, line := range lines(out) {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, e1 := parseI32(f[0])
		ppid, e2 := parseI32(f[1])
		rss, e3 := strconv.ParseUint(f[2], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil {
			continue
		}
		v = append(v, Proc{PID: pid, PPID: ppid, RSSKiB: rss, Argv: strings.Join(f[3:], " ")})
	}
	return v
}

func exeName(argv string) string {
	first := ""
	if f := strings.Fields(argv); len(f) > 0 {
		first = f[0]
	}
	if i := strings.LastIndexByte(first, '/'); i >= 0 {
		return first[i+1:]
	}
	return first
}

func isHerdr(p Proc) bool {
	return exeName(p.Argv) == "herdr"
}

func childIndex(procs []Proc) map[int32][]int32 {
	children := map[int32][]int32{}
	for _, p := range procs {
		children[p.PPID] = append(children[p.PPID], p.PID)
	}
	return children
}

func procsByPID(procs []Proc) map[int32]*Proc {
	m := make(map[int32]*Proc, len(procs))
	for i := range procs {
		m[procs[i].PID] = &procs[i]
	}
	return m
}

func herdrRoots(procs []Proc, byPID map[int32]*Proc) []int32 {
	var roots []int32
	for _, p := range procs {
		if !isHerdr(p) {
			continue
		}
		root := true
		cur := p.PPID
		for range 64 {
			parent, ok := byPID[cur]
			if !ok {
				break
			}
			if isHerdr(*parent) {
				root = false
				break
			}
			cur = parent.PPID
		}
		if root {
			roots = append(roots, p.PID)
		}
	}
	return roots
}

func ownerOf(isDaemon, isHerdrProc bool, botID, paneID string) string {
	switch {
	case isDaemon:
		return "daemon"
	case isHerdrProc:
		return "herdr"
	case botID != "":
		return "bot"
	case paneID != "":
		return "pane"
	default:
		return "unknown"
	}
}

func scan(out string, daemonExes []string) ([]Proc, []rawProc) {
	tree, envSection := splitSections(out)
	procs := parsePs(tree)
	envs := parseEnv(envSection)
	byPID := procsByPID(procs)
	index := make(map[int32]int, len(procs))
	for i, p := range procs {
		index[p.PID] = i
	}
	children := childIndex(procs)

	var inTree []int32
	seen := map[int32]bool{}
	for _, root := range herdrRoots(procs, byPID) {
		stack := []int32{root}
		for len(stack) > 0 {
			pid := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[pid] {
				continue
			}
			seen[pid] = true
			inTree = append(inTree, pid)
			stack = append(stack, children[pid]...)
		}
	}
	for _, p := range procs {
		if seen[p.PID] {
			continue
		}
		blob, ok := envs[p.PID]
		if !ok {
			continue
		}
		if envValue(blob, "HERDR_PANE_ID") == "" && envValue(blob, "AM_BOT_ID") == "" {
			continue
		}
		seen[p.PID] = true
		inTree = append(inTree, p.PID)
	}
	daemons := daemonPIDs(procs, children, daemonExes)

	var raws []rawProc
	for _, pid := range inTree {
		i, ok := index[pid]
		if !ok {
			continue
		}
		p := procs[i]
		bytes := p.RSSKiB * 1024
		var kids uint32
		stack := append([]int32(nil), children[pid]...)
		walked := map[int32]bool{}
		for len(stack) > 0 {
			c := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if c == pid || walked[c] {
				continue
			}
			walked[c] = true
			if cp, ok := byPID[c]; ok {
				bytes += cp.RSSKiB * 1024
				kids++
			}
			stack = append(stack, children[c]...)
		}
		blob, hasEnv := envs[pid]
		var botID, paneID, socketPath string
		if hasEnv {
			botID = envValue(blob, "AM_BOT_ID")
			paneID = envValue(blob, "HERDR_PANE_ID")
			socketPath = envValue(blob, "HERDR_SOCKET_PATH")
		}
		raws = append(raws, rawProc{
			pIndex:       i,
			paneID:       paneID,
			socketPath:   socketPath,
			botID:        botID,
			owner:        ownerOf(daemons[pid], isHerdr(p), botID, paneID),
			subtreeBytes: bytes,
			children:     kids,
		})
	}
	return procs, raws
}

func daemonPIDs(procs []Proc, children map[int32][]int32, daemonExes []string) map[int32]bool {
	out := map[int32]bool{}
	var stack []int32
	for _, p := range procs {
		if containsStr(daemonExes, exeName(p.Argv)) {
			stack = append(stack, p.PID)
		}
	}
	for len(stack) > 0 {
		pid := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if out[pid] {
			continue
		}
		out[pid] = true
		stack = append(stack, children[pid]...)
	}
	return out
}

func listed(procs []Proc, raws []rawProc) []MemProcess {
	rows := make([]MemProcess, 0, len(raws))
	for _, r := range raws {
		p := procs[r.pIndex]
		exe := exeName(p.Argv)
		if !containsStr(listedExes, exe) || r.subtreeBytes < minSubtreeBytes {
			continue
		}
		rows = append(rows, MemProcess{
			PID:          p.PID,
			PPID:         p.PPID,
			RSSBytes:     p.RSSKiB * 1024,
			Exe:          exe,
			Argv:         p.Argv,
			PaneID:       optStr(r.paneID),
			SocketPath:   optStr(r.socketPath),
			BotID:        optStr(r.botID),
			Owner:        r.owner,
			SubtreeBytes: r.subtreeBytes,
			Children:     r.children,
		})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].SubtreeBytes != rows[j].SubtreeBytes {
			return rows[i].SubtreeBytes > rows[j].SubtreeBytes
		}
		return rows[i].PID < rows[j].PID
	})
	return rows
}

func ProcessesFromDump(out string, daemonExes []string) []MemProcess {
	procs, raws := scan(out, daemonExes)
	return listed(procs, raws)
}

type BotTotal struct {
	Bytes uint64
	Panes map[string]bool
}

func BotTotalsFromDump(out string, daemonExes []string) map[string]*BotTotal {
	procs, raws := scan(out, daemonExes)
	totals := map[string]*BotTotal{}
	for _, r := range raws {
		if r.botID == "" || r.owner != "bot" {
			continue
		}
		e, ok := totals[r.botID]
		if !ok {
			e = &BotTotal{Panes: map[string]bool{}}
			totals[r.botID] = e
		}
		e.Bytes += procs[r.pIndex].RSSKiB * 1024
		if r.paneID != "" {
			e.Panes[r.socketPath+"|"+r.paneID] = true
		}
	}
	return totals
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
