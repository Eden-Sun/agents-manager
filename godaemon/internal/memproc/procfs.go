package memproc

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"net/netip"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const procRootDefault = "/proc"

type ProcFS struct {
	FS   ports.LocalFS
	Root string
}

type procStat struct {
	ppid   int32
	comm   string
	rssKiB uint64
}

type listenSocket struct {
	inode uint64
	addr  string
}

func (p *ProcFS) root() string {
	if p.Root == "" {
		return procRootDefault
	}
	return p.Root
}

func (p *ProcFS) procPath(pid int32, parts ...string) string {
	return path.Join(append([]string{p.root(), strconv.FormatInt(int64(pid), 10)}, parts...)...)
}

func (p *ProcFS) ShellTree(ctx context.Context, shellPID int32) (string, bool, error) {
	parent, err := p.allParents(ctx)
	if err != nil {
		return "", false, err
	}
	if _, ok := parent[shellPID]; !ok {
		return "", false, nil
	}
	var tree, env strings.Builder
	for _, pid := range subtreeFromParents(parent, shellPID) {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		st, ok := p.readStat(ctx, pid)
		if !ok {
			continue
		}
		fmt.Fprintf(&tree, "%d %d %d %s\n", pid, st.ppid, st.rssKiB, p.argv(ctx, pid, st.comm))
		if raw, err := p.FS.ReadFile(ctx, p.procPath(pid, "environ"), 0); err == nil && len(raw) > 0 {
			fmt.Fprintf(&env, "%d NUL:%s\n", pid, base64.StdEncoding.EncodeToString(raw))
		}
	}
	return tree.String() + markerStart + "\n" + markerEnv + "\n" + markerLinuxEnv + "\n" + env.String(), true, nil
}

func (p *ProcFS) Listen(ctx context.Context, pids []int32) (string, error) {
	listening := p.listeningSockets(ctx)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(listening) == 0 {
		return "", nil
	}
	if pids == nil {
		all, err := p.allPIDs(ctx)
		if err != nil {
			return "", err
		}
		pids = all
	}
	var out strings.Builder
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		mine := p.socketInodes(ctx, pid)
		var addrs []string
		for _, l := range listening {
			if mine[l.inode] {
				addrs = append(addrs, l.addr)
			}
		}
		if len(addrs) == 0 {
			continue
		}
		fmt.Fprintf(&out, "p%d\n", pid)
		for _, a := range addrs {
			fmt.Fprintf(&out, "n%s\n", a)
		}
	}
	return out.String(), nil
}

func (p *ProcFS) allParents(ctx context.Context) (map[int32]int32, error) {
	entries, err := p.FS.ReadDir(ctx, p.root())
	if err != nil {
		return nil, err
	}
	parent := map[int32]int32{}
	for _, e := range entries {
		pid, ok := parsePID(e.Name())
		if !ok {
			continue
		}
		if st, ok := p.readStat(ctx, pid); ok {
			parent[pid] = st.ppid
		}
	}
	return parent, nil
}

func (p *ProcFS) allPIDs(ctx context.Context) ([]int32, error) {
	entries, err := p.FS.ReadDir(ctx, p.root())
	if err != nil {
		return nil, err
	}
	pids := []int32{}
	for _, e := range entries {
		if pid, ok := parsePID(e.Name()); ok {
			pids = append(pids, pid)
		}
	}
	sort.Slice(pids, func(i, j int) bool { return pids[i] < pids[j] })
	return pids, nil
}

func (p *ProcFS) readStat(ctx context.Context, pid int32) (procStat, bool) {
	raw, err := p.FS.ReadFile(ctx, p.procPath(pid, "stat"), 0)
	if err != nil {
		return procStat{}, false
	}
	return parseStat(string(raw))
}

func (p *ProcFS) argv(ctx context.Context, pid int32, comm string) string {
	raw, _ := p.FS.ReadFile(ctx, p.procPath(pid, "cmdline"), 0)
	var parts []string
	for _, a := range bytes.Split(raw, []byte{0}) {
		if len(a) > 0 {
			parts = append(parts, strings.ToValidUTF8(string(a), "�"))
		}
	}
	if len(parts) == 0 {
		return "[" + comm + "]"
	}
	return strings.NewReplacer("\n", " ", "\r", " ").Replace(strings.Join(parts, " "))
}

func (p *ProcFS) listeningSockets(ctx context.Context) []listenSocket {
	var out []listenSocket
	for _, f := range []struct {
		name string
		v6   bool
	}{{"net/tcp", false}, {"net/tcp6", true}} {
		raw, err := p.FS.ReadFile(ctx, path.Join(p.root(), f.name), 0)
		if err != nil {
			continue
		}
		lines := strings.Split(string(raw), "\n")
		for _, line := range lines[min(1, len(lines)):] {
			fields := strings.Fields(line)
			if len(fields) < 10 || fields[3] != "0A" {
				continue
			}
			addr, ok := endpoint(fields[1], f.v6)
			if !ok {
				continue
			}
			inode, err := strconv.ParseUint(fields[9], 10, 64)
			if err != nil || inode == 0 {
				continue
			}
			out = append(out, listenSocket{inode: inode, addr: addr})
		}
	}
	return out
}

func (p *ProcFS) socketInodes(ctx context.Context, pid int32) map[uint64]bool {
	set := map[uint64]bool{}
	fdDir := p.procPath(pid, "fd")
	entries, err := p.FS.ReadDir(ctx, fdDir)
	if err != nil {
		return set
	}
	for _, e := range entries {
		target, err := p.FS.Readlink(ctx, path.Join(fdDir, e.Name()))
		if err != nil {
			continue
		}
		if ino, ok := socketInode(target); ok {
			set[ino] = true
		}
	}
	return set
}

func parsePID(name string) (int32, bool) {
	v, err := strconv.ParseInt(name, 10, 32)
	if err != nil {
		return 0, false
	}
	return int32(v), true
}

func parseStat(stat string) (procStat, bool) {
	open := strings.IndexByte(stat, '(')
	closeAt := strings.LastIndexByte(stat, ')')
	if open < 0 || closeAt < open {
		return procStat{}, false
	}
	fields := strings.Fields(stat[closeAt+1:])
	if len(fields) < 22 {
		return procStat{}, false
	}
	ppid, err := strconv.ParseInt(fields[1], 10, 32)
	if err != nil {
		return procStat{}, false
	}
	pages, err := strconv.ParseUint(fields[21], 10, 64)
	if err != nil {
		return procStat{}, false
	}
	return procStat{ppid: int32(ppid), comm: stat[open+1 : closeAt], rssKiB: saturatingMul4(pages)}, true
}

func saturatingMul4(pages uint64) uint64 {
	if pages > math.MaxUint64/4 {
		return math.MaxUint64
	}
	return pages * 4
}

func subtreeFromParents(parent map[int32]int32, root int32) []int32 {
	members := []int32{root}
	for at := 0; at < len(members); at++ {
		cur := members[at]
		var kids []int32
		for pid, pp := range parent {
			if pp == cur && !containsPID(members, pid) {
				kids = append(kids, pid)
			}
		}
		sort.Slice(kids, func(i, j int) bool { return kids[i] < kids[j] })
		members = append(members, kids...)
	}
	return members
}

func socketInode(target string) (uint64, bool) {
	rest, ok := strings.CutPrefix(target, "socket:[")
	if !ok {
		return 0, false
	}
	num, ok := strings.CutSuffix(rest, "]")
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseUint(num, 10, 64)
	return v, err == nil
}

func endpoint(field string, v6 bool) (string, bool) {
	addr, portHex, ok := strings.Cut(field, ":")
	if !ok {
		return "", false
	}
	port, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return "", false
	}
	if v6 {
		raw, ok := hexWords(addr, 4)
		if !ok {
			return "", false
		}
		ip := netip.AddrFrom16([16]byte(raw))
		if ip.IsUnspecified() {
			return fmt.Sprintf("*:%d", port), true
		}
		return fmt.Sprintf("[%s]:%d", ip, port), true
	}
	raw, ok := hexWords(addr, 1)
	if !ok {
		return "", false
	}
	ip := netip.AddrFrom4([4]byte(raw))
	if ip.IsUnspecified() {
		return fmt.Sprintf("*:%d", port), true
	}
	return fmt.Sprintf("%s:%d", ip, port), true
}

func hexWords(addr string, words int) ([]byte, bool) {
	if len(addr) != words*8 {
		return nil, false
	}
	out := make([]byte, 0, words*4)
	for i := 0; i < words; i++ {
		v, err := strconv.ParseUint(addr[i*8:i*8+8], 16, 32)
		if err != nil {
			return nil, false
		}
		out = binary.NativeEndian.AppendUint32(out, uint32(v))
	}
	return out, true
}
