package memproc

import (
	"sort"
	"strings"
)

var shellExes = []string{"bash", "zsh", "sh", "fish", "dash", "ksh", "login", "-zsh", "-bash"}

var agentCLIs = []string{"claude", "codex", "grok", "agy", "muse"}

var scriptRunners = []string{"node", "bun", "deno"}

type PaneFacts struct {
	BotIDs     []string
	ProjectIDs []string
	PIDs       []int32
	ListenPIDs []int32
	Foreground *string
	ShellOnly  bool
	EnvSeen    bool
}

func baseNoJS(s string) string {
	base := s
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		base = s[i+1:]
	}
	if t, ok := strings.CutSuffix(base, ".js"); ok {
		return t
	}
	if t, ok := strings.CutSuffix(base, ".mjs"); ok {
		return t
	}
	return base
}

func isAgentCLIName(name string) bool {
	return containsStr(agentCLIs, name) || strings.HasPrefix(name, museBinPrefix)
}

func isAgentCLI(argv string) bool {
	_, ok := agentCLIOf(argv)
	return ok
}

func agentCLIOf(argv string) (string, bool) {
	exe := baseNoJS(exeName(argv))
	if isAgentCLIName(exe) {
		return exe, true
	}
	if !containsStr(scriptRunners, exe) {
		return "", false
	}
	fields := strings.Fields(argv)
	for _, a := range fields[min(1, len(fields)):] {
		if strings.HasPrefix(a, "-") {
			continue
		}
		script := baseNoJS(a)
		return script, isAgentCLIName(script)
	}
	return "", false
}

func PaneFactsForShell(out, paneID string, shellPID int32) (PaneFacts, bool) {
	tree, envSection := splitSections(out)
	procs := parsePs(tree)
	envs := parseEnv(envSection)
	byPID := procsByPID(procs)
	root, ok := byPID[shellPID]
	if !ok {
		return PaneFacts{}, false
	}
	children := childIndex(procs)

	order := []int32{shellPID}
	seen := map[int32]bool{shellPID: true}
	for at := 0; at < len(order); at++ {
		kids := append([]int32(nil), children[order[at]]...)
		sort.Slice(kids, func(i, j int) bool { return kids[i] < kids[j] })
		for _, k := range kids {
			if !seen[k] {
				seen[k] = true
				order = append(order, k)
			}
		}
	}

	var f PaneFacts
	rootIsShell := containsStr(shellExes, exeName(root.Argv))
	for _, pid := range order {
		p, ok := byPID[pid]
		if !ok {
			continue
		}
		f.PIDs = append(f.PIDs, pid)
		if !isAgentCLI(p.Argv) {
			f.ListenPIDs = append(f.ListenPIDs, pid)
		}
		isShell := containsStr(shellExes, exeName(p.Argv))
		if f.Foreground == nil && !isHerdr(*p) && !isShell {
			argv := p.Argv
			f.Foreground = &argv
		}
		blob, ok := envs[pid]
		if !ok {
			continue
		}
		if envValue(blob, "HERDR_PANE_ID") != paneID {
			continue
		}
		f.EnvSeen = true
		if v := envValue(blob, "AM_BOT_ID"); v != "" && !containsStr(f.BotIDs, v) {
			f.BotIDs = append(f.BotIDs, v)
		}
		if v := envValue(blob, "AM_PROJECT_ID"); v != "" && !containsStr(f.ProjectIDs, v) {
			f.ProjectIDs = append(f.ProjectIDs, v)
		}
	}
	f.ShellOnly = rootIsShell && len(f.PIDs) == 1
	return f, true
}

func PidsInPane(out, paneID string, herdrSession *string) []int32 {
	_, envSection := splitSections(out)
	var pids []int32
	for pid, env := range parseEnv(envSection) {
		if envValue(env, "HERDR_PANE_ID") != paneID {
			continue
		}
		if herdrSession != nil {
			if have := envValue(env, "HERDR_SESSION"); have != "" && have != *herdrSession {
				continue
			}
		}
		pids = append(pids, pid)
	}
	sort.Slice(pids, func(i, j int) bool { return pids[i] < pids[j] })
	return pids
}
