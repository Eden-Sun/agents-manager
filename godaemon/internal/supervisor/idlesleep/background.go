package idlesleep

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
)

var backgroundShells = []string{"bash", "zsh", "sh", "dash", "ksh", "fish"}

var backgroundTools = []string{"cargo", "rustc", "bun", "bunx", "npm", "pnpm", "yarn", "tsc", "vite", "make", "pytest", "sccache"}

func BackgroundProcs(psTree string, shellPID int32) ([]string, bool) {
	procs := memproc.ParsePs(psTree)
	byPID := make(map[int32]memproc.Proc, len(procs))
	for _, p := range procs {
		byPID[p.PID] = p
	}
	if _, ok := byPID[shellPID]; !ok {
		return nil, false
	}
	children := memproc.ChildIndex(procs)
	order := []int32{shellPID}
	seen := map[int32]bool{shellPID: true}
	for at := 0; at < len(order); at++ {
		kids := slices.Clone(children[order[at]])
		slices.Sort(kids)
		for _, k := range kids {
			if !seen[k] {
				seen[k] = true
				order = append(order, k)
			}
		}
	}
	out := []string{}
	for _, pid := range order[1:] {
		p, ok := byPID[pid]
		if !ok {
			continue
		}
		exe := strings.TrimLeft(memproc.ExeName(p.Argv), "-")
		if !slices.Contains(backgroundShells, exe) && !slices.Contains(backgroundTools, exe) {
			continue
		}
		if !slices.Contains(out, p.Argv) {
			out = append(out, p.Argv)
		}
	}
	return out, true
}

type BackgroundKind int

const (
	BackgroundNone BackgroundKind = iota
	BackgroundRunning
	BackgroundUnknown
)

type BackgroundWork struct {
	Kind   BackgroundKind
	Procs  []string
	Reason string
}

func unknownWork(reason string) BackgroundWork {
	return BackgroundWork{Kind: BackgroundUnknown, Reason: reason}
}

func judgeBackground(psTree string, psErr error, shellPID int32) BackgroundWork {
	if psErr != nil {
		return unknownWork("ps 行程樹讀不到：" + psErr.Error())
	}
	found, ok := BackgroundProcs(psTree, shellPID)
	switch {
	case !ok:
		return unknownWork(fmt.Sprintf("pane 的 shell（pid %d）不在 ps 行程樹裡，證明不了它底下沒有背景工作", shellPID))
	case len(found) == 0:
		return BackgroundWork{Kind: BackgroundNone}
	}
	return BackgroundWork{Kind: BackgroundRunning, Procs: found}
}
