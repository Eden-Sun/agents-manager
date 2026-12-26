package preview

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	PortStart       uint16 = 5180
	PortSpan        uint16 = 100
	StartTimeoutSec int64  = 60
	SourceSpawned          = "spawned"
	SourceAttached         = "attached"
	SearchDepth            = 3
	SearchMaxDirs          = 2000
	MaxCandidates          = 20
	tailLines              = 40
)

const maxPackageJSONBytes = 1 << 20

var configNames = [4]string{"vite.config.ts", "vite.config.mts", "vite.config.js", "vite.config.mjs"}

var skipDirs = [6]string{"node_modules", "target", "dist", "build", "worktrees", "vendor"}

type Status int

const (
	StatusOff Status = iota
	StatusStarting
	StatusRunning
	StatusFailed
)

func (s Status) String() string {
	switch s {
	case StatusStarting:
		return "starting"
	case StatusRunning:
		return "running"
	case StatusFailed:
		return "failed"
	case StatusOff:
	}
	return "off"
}

func ParseStatus(s string) Status {
	switch s {
	case "starting":
		return StatusStarting
	case "running":
		return StatusRunning
	case "failed":
		return StatusFailed
	}
	return StatusOff
}

func (s Status) IsLive() bool {
	return s == StatusStarting || s == StatusRunning
}

type RepoKey struct {
	Common    string
	Origin    string
	HasOrigin bool
}

func SameRepo(a, b RepoKey) bool {
	return a.Common == b.Common || (a.HasOrigin && b.HasOrigin && a.Origin == b.Origin)
}

func ParseRepoKey(dir, commonOut, originOut string) (RepoKey, bool) {
	common := strings.TrimSpace(commonOut)
	if common == "" {
		return RepoKey{}, false
	}
	abs := common
	if !strings.HasPrefix(common, "/") {
		abs = joinPath(dir, common)
	}
	resolved := abs
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		if a, err := filepath.Abs(r); err == nil {
			resolved = a
		}
	}
	k := RepoKey{Common: resolved}
	if o := strings.TrimSpace(originOut); o != "" {
		k.Origin, k.HasOrigin = o, true
	}
	return k, true
}

type ViteProc struct {
	PID  int32
	Port uint16
	Cwd  string
	Kind string
}

func skipped(name string) bool {
	return strings.HasPrefix(name, ".") || slices.Contains(skipDirs[:], name)
}

type found struct {
	depth int
	dir   string
}

func DetectDirs(cwd string, exists func(string) bool, subdirs func(string) []string, hasDevScript func(string) bool) ([]string, []string) {
	hasConfig := func(dir string) bool {
		for _, n := range configNames {
			if exists(joinPath(dir, n)) {
				return true
			}
		}
		return false
	}
	var hits []found
	level := []string{cwd}
	visited := 0
	for depth := 0; depth <= SearchDepth; depth++ {
		var next []string
		for _, dir := range level {
			if visited >= SearchMaxDirs {
				break
			}
			visited++
			if hasConfig(dir) {
				hits = append(hits, found{depth, dir})
				continue
			}
			if hasDevScript(dir) {
				hits = append(hits, found{depth, dir})
			}
			if depth == SearchDepth {
				continue
			}
			var subs []string
			for _, p := range subdirs(dir) {
				if n, ok := fileName(p); ok && !skipped(n) {
					subs = append(subs, p)
				}
			}
			sort.SliceStable(subs, func(i, j int) bool { return comparePath(subs[i], subs[j]) < 0 })
			next = append(next, subs...)
		}
		level = next
	}
	web := joinPath(cwd, "web")
	rank := func(f found) int {
		switch {
		case pathEq(f.dir, cwd):
			return 0
		case pathEq(f.dir, web):
			return 1
		}
		return 2 + f.depth
	}
	sort.SliceStable(hits, func(i, j int) bool {
		ri, rj := rank(hits[i]), rank(hits[j])
		if ri != rj {
			return ri < rj
		}
		return comparePath(hits[i].dir, hits[j].dir) < 0
	})
	if len(hits) > MaxCandidates {
		hits = hits[:MaxCandidates]
	}
	if len(hits) > 0 {
		out := make([]string, len(hits))
		for i, h := range hits {
			out[i] = h.dir
		}
		return out, nil
	}
	var tried []string
	for _, dir := range []string{cwd, joinPath(cwd, "web")} {
		for _, n := range configNames {
			tried = append(tried, joinPath(dir, n))
		}
	}
	tried = append(tried, joinPath(joinPath(cwd, "**"), "vite.config.*")+fmt.Sprintf("、package.json 的 dev script（最多 %d 層）", SearchDepth))
	return nil, tried
}

func DevKind(cmd string) (string, bool) {
	toks := strings.Fields(cmd)
	has := func(w string) bool { return slices.Contains(toks, w) }
	for _, t := range toks {
		base := t
		if i := strings.LastIndex(t, "/"); i >= 0 {
			base = t[i+1:]
		}
		var kind string
		switch {
		case base == "vite" || base == "vite.js":
			kind = "vite"
		case base == "next-server":
			kind = "next"
		case base == "next" && (has("dev") || has("start")):
			kind = "next"
		case base == "webpack" || base == "webpack-dev-server":
			kind = "webpack"
		case base == "astro":
			kind = "astro"
		case base == "remix" || base == "remix-serve":
			kind = "remix"
		case base == "storybook" || base == "start-storybook":
			kind = "storybook"
		case base == "nuxt" || base == "nuxi":
			kind = "nuxt"
		case base == "rsbuild":
			kind = "rsbuild"
		case base == "parcel":
			kind = "parcel"
		case base == "ng" && has("serve"):
			kind = "angular"
		case base == "react-scripts":
			kind = "react-scripts"
		case base == "bun" && has("--hot"):
			kind = "bun"
		default:
			continue
		}
		return kind, true
	}
	return "", false
}

func isInfrastructure(cmd string) bool {
	first := ""
	if f := strings.Fields(cmd); len(f) > 0 {
		first = f[0]
	}
	base := first
	if i := strings.LastIndex(first, "/"); i >= 0 {
		base = first[i+1:]
	}
	base = strings.TrimSuffix(strings.TrimRight(strings.TrimLeft(base, "-"), ":"), ".exe")
	if base == "agents-managerd" || strings.HasPrefix(base, "agents-managerd-") {
		return true
	}
	return slices.Contains([]string{"ssh", "sshd", "postgres", "mysqld", "mongod", "redis-server", "herdr", "launchd"}, base)
}

func norm(p string) string {
	t := strings.TrimRight(p, "/")
	if t == "" {
		return "/"
	}
	return t
}

func UnderAny(cwd string, roots []string) bool {
	c := norm(cwd)
	for _, root := range roots {
		r := norm(root)
		if c == r || (len(c) > len(r) && strings.HasPrefix(c, r) && c[len(r)] == '/') {
			return true
		}
	}
	return false
}

func ClassifyListener(cmd, cwd string, roots []string) (string, bool) {
	if k, ok := DevKind(cmd); ok {
		return k, true
	}
	if UnderAny(cwd, roots) && !isInfrastructure(cmd) {
		return "unknown", true
	}
	return "", false
}

func ParsePSCommands(out string) map[int32]string {
	m := map[int32]string{}
	for _, l := range rustLines(out) {
		l = strings.TrimLeftFunc(l, isRustWhitespace)
		i := strings.IndexFunc(l, isRustWhitespace)
		if i < 0 {
			continue
		}
		pid, ok := parseI32(l[:i])
		if !ok {
			continue
		}
		_, size := firstRune(l[i:])
		m[pid] = strings.TrimFunc(l[i+size:], isRustWhitespace)
	}
	return m
}

func ParseLsofCwd(out string) map[int32]string {
	m := map[int32]string{}
	var cur int32
	has := false
	for _, l := range rustLines(out) {
		if r, ok := strings.CutPrefix(l, "p"); ok {
			cur, has = parseI32(strings.TrimFunc(r, isRustWhitespace))
		} else if r, ok := strings.CutPrefix(l, "n"); ok && has {
			m[cur] = r
		}
	}
	return m
}

func ParseLsof(out string) map[int32][]uint16 {
	by := map[int32][]uint16{}
	var cur int32
	has := false
	for _, line := range rustLines(out) {
		_, size := firstRune(line)
		tag, rest := line[:size], line[size:]
		switch tag {
		case "p":
			cur, has = parseI32(strings.TrimFunc(rest, isRustWhitespace))
		case "n":
			if !has {
				continue
			}
			p := rest
			if i := strings.LastIndex(rest, ":"); i >= 0 {
				p = rest[i+1:]
			}
			port, ok := parseU16(strings.TrimFunc(p, isRustWhitespace))
			if !ok {
				continue
			}
			if !slices.Contains(by[cur], port) {
				by[cur] = append(by[cur], port)
			}
		}
	}
	for pid := range by {
		slices.Sort(by[pid])
	}
	return by
}

func JoinServers(ports map[int32][]uint16, cwds, cmds map[int32]string, roots []string, ownPID int32) []ViteProc {
	var v []ViteProc
	for pid, ps := range ports {
		cwd, ok := cwds[pid]
		if !ok || pid == ownPID {
			continue
		}
		kind, ok := ClassifyListener(cmds[pid], cwd, roots)
		if !ok {
			continue
		}
		for _, port := range ps {
			v = append(v, ViteProc{PID: pid, Port: port, Cwd: cwd, Kind: kind})
		}
	}
	sort.SliceStable(v, func(i, j int) bool {
		if v[i].Port != v[j].Port {
			return v[i].Port < v[j].Port
		}
		return v[i].PID < v[j].PID
	})
	return v
}

type Relation int

const (
	RelationSameDir Relation = iota
	RelationSameRepo
	RelationOther
)

func (r Relation) String() string {
	switch r {
	case RelationSameDir:
		return "same_dir"
	case RelationSameRepo:
		return "same_repo"
	case RelationOther:
	}
	return "other"
}

func RelationOf(p ViteProc, cands []string, mine, theirs *RepoKey) Relation {
	for _, c := range cands {
		if norm(c) == norm(p.Cwd) {
			return RelationSameDir
		}
	}
	if mine != nil && theirs != nil && SameRepo(*mine, *theirs) {
		return RelationSameRepo
	}
	return RelationOther
}

func RepoName(key *RepoKey, dir string) string {
	base := func(p string) (string, bool) { return fileName(norm(p)) }
	if key != nil {
		common := norm(key.Common)
		var named string
		var ok bool
		if n, has := fileName(common); has && n == ".git" {
			if parent, has := parentPath(common); has {
				named, ok = base(parent)
			}
		} else {
			named, ok = base(key.Common)
		}
		if ok {
			return named
		}
	}
	if n, ok := base(dir); ok {
		return n
	}
	return dir
}

func Classify(procs []ViteProc, candidates []string) (*ViteProc, []ViteProc) {
	var hit *ViteProc
	for _, c := range candidates {
		for i := range procs {
			if norm(procs[i].Cwd) == norm(c) {
				p := procs[i]
				hit = &p
				break
			}
		}
		if hit != nil {
			break
		}
	}
	var others []ViteProc
	for _, p := range procs {
		if hit != nil && p == *hit {
			continue
		}
		others = append(others, p)
	}
	return hit, others
}

func PickPort(taken, listening map[uint16]bool) (uint16, bool) {
	for p := PortStart; p < PortStart+PortSpan; p++ {
		if !taken[p] && !listening[p] {
			return p, true
		}
	}
	return 0, false
}

func ParseDevScript(raw string) (string, bool) {
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		return "", false
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	scripts, ok := obj["scripts"].(map[string]any)
	if !ok {
		return "", false
	}
	dev, ok := scripts["dev"].(string)
	if !ok {
		return "", false
	}
	dev = strings.TrimFunc(dev, isRustWhitespace)
	return dev, dev != ""
}

func readDevScript(dir string) (string, bool) {
	f, err := os.OpenFile(joinPath(dir, "package.json"), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, maxPackageJSONBytes+1))
	if err != nil || len(b) > maxPackageJSONBytes || !utf8Valid(b) {
		return "", false
	}
	return ParseDevScript(string(b))
}

func RunCommand(devScript *string, kind string, allowLAN bool, port uint16) string {
	switch {
	case devScript != nil && !allowLAN:
		return PinDevCommand("bun run dev", kind)
	case devScript != nil:
		return "bun run dev"
	}
	return Command(allowLAN, port)
}

func Command(allowLAN bool, port uint16) string {
	bind := "127.0.0.1"
	if allowLAN {
		bind = "0.0.0.0"
	}
	return fmt.Sprintf("bunx vite --host %s --port %d --strictPort", bind, port)
}

type Observed struct {
	PaneAlive *bool
	Listening bool
}

type Next struct {
	Move bool
	To   Status
	Why  string
}

func stay() Next                   { return Next{} }
func to(s Status, why string) Next { return Next{Move: true, To: s, Why: why} }

func NextStatus(cur Status, attached bool, obs Observed, elapsedSecs int64) Next {
	gone := obs.PaneAlive != nil && !*obs.PaneAlive
	switch cur {
	case StatusStarting:
		switch {
		case obs.Listening:
			return to(StatusRunning, "")
		case gone:
			return to(StatusFailed, "pane 在 vite 起來之前就被關了")
		case elapsedSecs >= StartTimeoutSec:
			return to(StatusFailed, "60 秒內沒有偵測到 listen 的 port")
		}
		return stay()
	case StatusRunning:
		switch {
		case gone:
			return to(StatusOff, "")
		case attached && !obs.Listening:
			return to(StatusOff, "")
		case !obs.Listening:
			return to(StatusFailed, "vite 已經停了（port 不再 listen）")
		}
		return stay()
	case StatusOff, StatusFailed:
	}
	return stay()
}
