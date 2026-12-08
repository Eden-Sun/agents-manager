package memproc

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

const (
	machineMark = "__AM_MACHINE__"
	psMark      = "__AM_PS__"
	psCmd       = "ps -Awwo pid=,ppid=,rss=,args= 2>/dev/null"
	machineCmd  = "if [ -r /proc/meminfo ]; then cat /proc/meminfo 2>/dev/null; head -n 1 /proc/stat 2>/dev/null; sleep 0.2 2>/dev/null; head -n 1 /proc/stat 2>/dev/null; else sysctl -n hw.memsize 2>/dev/null; vm_stat 2>/dev/null; top -l 2 -n 0 -s 1 2>/dev/null | grep 'CPU usage'; fi"
)

func sampleCmd() string {
	return "echo " + machineMark + "; " + machineCmd + "; echo " + psMark + "; " + psCmd
}

type MachineMem struct {
	TotalBytes     uint64   `json:"total_bytes"`
	AvailableBytes uint64   `json:"available_bytes"`
	CPUPct         *float64 `json:"cpu_pct"`
}

type BrowserMem struct {
	Name      string `json:"name"`
	Tabs      uint32 `json:"tabs"`
	Bytes     uint64 `json:"bytes"`
	Processes uint32 `json:"processes"`
}

type HostMem struct {
	Host        string       `json:"host"`
	HerdrBytes  uint64       `json:"herdr_bytes"`
	AgentsBytes uint64       `json:"agents_bytes"`
	TotalBytes  uint64       `json:"total_bytes"`
	Processes   uint32       `json:"processes"`
	Error       *string      `json:"error"`
	Browsers    []BrowserMem `json:"browsers"`
	Machine     *MachineMem  `json:"machine"`
}

type ProjectMem struct {
	ProjectID string `json:"project_id"`
	Host      string `json:"host"`
	Panes     uint32 `json:"panes"`
	Bytes     uint64 `json:"bytes"`
}

type MemSnapshot struct {
	TotalBytes  uint64       `json:"total_bytes"`
	HerdrBytes  uint64       `json:"herdr_bytes"`
	AgentsBytes uint64       `json:"agents_bytes"`
	Processes   uint32       `json:"processes"`
	Hosts       []HostMem    `json:"hosts"`
	Projects    []ProjectMem `json:"projects"`
}

func splitSample(out string) (*MachineMem, string) {
	pi := strings.Index(out, psMark)
	if pi < 0 {
		return nil, out
	}
	head := out[:pi]
	var machine *MachineMem
	if mi := strings.Index(head, machineMark); mi >= 0 {
		machine = parseMachine(head[mi+len(machineMark):])
	} else {
		machine = parseMachine(head)
	}
	return machine, out[pi+len(psMark):]
}

func parseCPUPct(out string) *float32 {
	type sample struct{ total, idle uint64 }
	var rows []sample
	for _, l := range lines(out) {
		rest, ok := strings.CutPrefix(strings.TrimLeft(l, " \t"), "cpu ")
		if !ok {
			continue
		}
		var vals []uint64
		for _, f := range strings.Fields(rest) {
			if v, err := strconv.ParseUint(f, 10, 64); err == nil {
				vals = append(vals, v)
			}
		}
		if len(vals) < 4 {
			continue
		}
		var total uint64
		for _, v := range vals {
			total += v
		}
		idle := vals[3]
		if len(vals) > 4 {
			idle += vals[4]
		}
		rows = append(rows, sample{total, idle})
	}
	if len(rows) >= 2 {
		t1, i1, t2, i2 := rows[0].total, rows[0].idle, rows[1].total, rows[1].idle
		dt := satSub(t2, t1)
		di := satSub(i2, i1)
		if dt > 0 {
			busy := satSub(dt, di)
			pct := float32(math.Min(math.Max(float64(busy)/float64(dt)*100, 0), 100))
			return &pct
		}
	}
	var topLines []string
	for _, l := range lines(out) {
		if strings.Contains(l, "CPU usage:") {
			topLines = append(topLines, l)
		}
	}
	if len(topLines) >= 2 {
		last := topLines[len(topLines)-1]
		for _, part := range strings.Split(last, ",") {
			part = strings.TrimSpace(part)
			numText, ok := strings.CutSuffix(part, "idle")
			if !ok {
				continue
			}
			numText = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(numText), "%"))
			idle, err := strconv.ParseFloat(numText, 32)
			if err != nil || math.IsInf(idle, 0) || math.IsNaN(idle) {
				continue
			}
			pct := float32(math.Min(math.Max(100-idle, 0), 100))
			return &pct
		}
	}
	return nil
}

func projectCPU(v *float32) *float64 {
	if v == nil {
		return nil
	}
	p := float64(*v)
	return &p
}

func satSub(a, b uint64) uint64 {
	if a < b {
		return 0
	}
	return a - b
}

func parseMachine(out string) *MachineMem {
	cpu := projectCPU(parseCPUPct(out))
	kib := func(key string) (uint64, bool) {
		for _, l := range lines(out) {
			if !strings.HasPrefix(strings.TrimLeft(l, " \t"), key) {
				continue
			}
			f := strings.Fields(l)
			if len(f) < 2 {
				return 0, false
			}
			v, err := strconv.ParseUint(f[1], 10, 64)
			return v, err == nil
		}
		return 0, false
	}
	if total, ok := kib("MemTotal:"); ok {
		if avail, ok2 := kib("MemAvailable:"); ok2 && total > 0 {
			return &MachineMem{TotalBytes: total * 1024, AvailableBytes: avail * 1024, CPUPct: cpu}
		}
	}
	var total uint64
	found := false
	for _, l := range lines(out) {
		if v, err := strconv.ParseUint(strings.TrimSpace(l), 10, 64); err == nil {
			total = v
			found = true
			break
		}
	}
	if !found || total == 0 {
		return nil
	}
	page := uint64(4096)
	for _, l := range lines(out) {
		if !strings.Contains(l, "page size of") {
			continue
		}
		f := strings.Fields(l)
		if len(f) >= 2 {
			if v, err := strconv.ParseUint(f[len(f)-2], 10, 64); err == nil {
				page = v
			}
		}
		break
	}
	pages := func(key string) uint64 {
		for _, l := range lines(out) {
			if !strings.HasPrefix(strings.TrimLeft(l, " \t"), key) {
				continue
			}
			v := l[strings.LastIndexByte(l, ':')+1:]
			v = strings.ReplaceAll(strings.ReplaceAll(strings.TrimRight(strings.TrimSpace(v), "."), ".", ""), ",", "")
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				return 0
			}
			return n
		}
		return 0
	}
	avail := (pages("Pages free") + pages("Pages inactive") + pages("Pages speculative") + pages("Pages purgeable")) * page
	if avail > total {
		avail = total
	}
	return &MachineMem{TotalBytes: total, AvailableBytes: avail, CPUPct: cpu}
}

func browserOf(argv string) string {
	switch {
	case strings.Contains(argv, "Google Chrome.app/") || strings.HasPrefix(argv, "/opt/google/chrome/"):
		return "Chrome"
	case strings.Contains(argv, "ego lite.app/") || strings.Contains(argv, "/ego.app/"):
		return "ego"
	default:
		return ""
	}
}

func sumBrowsers(out string) []BrowserMem {
	byName := map[string]*BrowserMem{}
	for _, p := range parsePs(out) {
		name := browserOf(p.Argv)
		if name == "" {
			continue
		}
		e, ok := byName[name]
		if !ok {
			e = &BrowserMem{Name: name}
			byName[name] = e
		}
		e.Processes++
		e.Bytes += p.RSSKiB * 1024
		if strings.Contains(p.Argv, "--type=renderer") {
			e.Tabs++
		}
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	browsers := make([]BrowserMem, 0, len(names))
	for _, n := range names {
		browsers = append(browsers, *byName[n])
	}
	return browsers
}

func sumHerdr(out, host string) HostMem {
	machine, out := splitSample(out)
	procs := parsePs(out)
	byPID := procsByPID(procs)
	children := childIndex(procs)
	roots := herdrRoots(procs, byPID)

	var herdrBytes, agentsBytes uint64
	var processes uint32
	seen := map[int32]bool{}
	for _, root := range roots {
		stack := []int32{root}
		for len(stack) > 0 {
			pid := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[pid] {
				continue
			}
			seen[pid] = true
			p, ok := byPID[pid]
			if !ok {
				continue
			}
			processes++
			if isHerdr(*p) {
				herdrBytes += p.RSSKiB * 1024
			} else {
				agentsBytes += p.RSSKiB * 1024
			}
			stack = append(stack, children[pid]...)
		}
	}
	return HostMem{
		Host:        host,
		HerdrBytes:  herdrBytes,
		AgentsBytes: agentsBytes,
		TotalBytes:  herdrBytes + agentsBytes,
		Processes:   processes,
		Browsers:    sumBrowsers(out),
		Machine:     machine,
	}
}

func failedHost(name, reason string) HostMem {
	return HostMem{Host: name, Error: &reason, Browsers: []BrowserMem{}}
}

func machineSignalsChanged(prev, next []HostMem) bool {
	if len(prev) != len(next) {
		return true
	}
	for i := range prev {
		a, b := prev[i], next[i]
		if a.Host != b.Host || (a.Error == nil) != (b.Error == nil) || len(a.Browsers) != len(b.Browsers) {
			return true
		}
		for j := range a.Browsers {
			if a.Browsers[j].Name != b.Browsers[j].Name || a.Browsers[j].Tabs != b.Browsers[j].Tabs {
				return true
			}
		}
		if a.Machine == nil || b.Machine == nil {
			if (a.Machine == nil) != (b.Machine == nil) {
				return true
			}
			continue
		}
		if absDiff(a.Machine.AvailableBytes, b.Machine.AvailableBytes) >= 64*1024*1024 {
			return true
		}
		if (a.Machine.CPUPct == nil) != (b.Machine.CPUPct == nil) {
			return true
		}
		if a.Machine.CPUPct != nil && int(math.Round(float64(*a.Machine.CPUPct))) != int(math.Round(float64(*b.Machine.CPUPct))) {
			return true
		}
	}
	return false
}

func absDiff(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return b - a
}

func projectsChanged(prev, next []ProjectMem) bool {
	if len(prev) != len(next) {
		return true
	}
	for i := range prev {
		a, b := prev[i], next[i]
		if a.ProjectID != b.ProjectID || a.Host != b.Host || a.Panes != b.Panes || absDiff(a.Bytes, b.Bytes) >= 1024*1024 {
			return true
		}
	}
	return false
}

func snapshotChanged(prev, next MemSnapshot) bool {
	return absDiff(prev.TotalBytes, next.TotalBytes) >= 1024*1024 ||
		len(prev.Hosts) != len(next.Hosts) ||
		projectsChanged(prev.Projects, next.Projects) ||
		machineSignalsChanged(prev.Hosts, next.Hosts)
}
