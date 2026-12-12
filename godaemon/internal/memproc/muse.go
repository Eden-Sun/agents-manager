package memproc

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

const museBinPrefix = "muse-bin-"

var museHookMarks = []string{"hook muse ", "hook.sh"}

func museBuild(argv string) (string, bool) {
	name, ok := agentCLIOf(argv)
	if !ok {
		return "", false
	}
	return strings.CutPrefix(name, museBinPrefix)
}

func MuseVersionOf(argvs []string) (string, bool) {
	version := ""
	for _, argv := range argvs {
		build, ok := museBuild(argv)
		if !ok {
			continue
		}
		core, ok := muse.CoreVersion(build)
		if !ok || (version != "" && core != version) {
			return "", false
		}
		version = core
	}
	return version, version != ""
}

func isMuseHook(argv string) bool {
	for _, mark := range museHookMarks {
		if strings.Contains(argv, mark) {
			return true
		}
	}
	return false
}

func MuseBackgroundShells(out string, shellPID int32) (uint32, bool) {
	tree, _ := splitSections(out)
	procs := parsePs(tree)
	byPID := procsByPID(procs)
	children := childIndex(procs)
	order := []int32{shellPID}
	seen := map[int32]bool{shellPID: true}
	for at := 0; at < len(order); at++ {
		kids := children[order[at]]
		if p, ok := byPID[order[at]]; ok {
			if _, isMuse := museBuild(p.Argv); isMuse {
				var n uint32
				for _, k := range kids {
					if kid, ok := byPID[k]; ok && containsStr(shellExes, exeName(kid.Argv)) && !isMuseHook(kid.Argv) {
						n++
					}
				}
				return n, true
			}
		}
		for _, k := range kids {
			if !seen[k] {
				seen[k] = true
				order = append(order, k)
			}
		}
	}
	return 0, false
}
