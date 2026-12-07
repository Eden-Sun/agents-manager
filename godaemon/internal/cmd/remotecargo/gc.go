package remotecargo

import (
	"cmp"
	"slices"
	"strings"
)

const (
	orphanIdleSecs = 10 * 60
	sharedIdleSecs = 3 * 3600
)

type gcPolicy struct {
	SharedIdleSecs uint64
	MaxShared      int
}

func defaultGCPolicy() gcPolicy {
	return gcPolicy{SharedIdleSecs: sharedIdleSecs, MaxShared: defaultRemote().MaxSharedDirs}
}

func gcPolicyFromCfg(r remoteCfg) gcPolicy {
	return gcPolicy{SharedIdleSecs: max(r.SharedIdleHours, 1) * 3600, MaxShared: r.MaxSharedDirs}
}

type leafKind int

const (
	leafShared leafKind = iota + 1
	leafJob
)

func isSharedLeaf(leaf string) bool {
	if leaf == "shared" {
		return true
	}
	n, ok := strings.CutPrefix(leaf, "shared-")
	return ok && n != "" && allBytes(n, isDigit)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isHexLower(c byte) bool { return isDigit(c) || (c >= 'a' && c <= 'f') }

func leafOf(root, path string) (leafKind, bool) {
	rel, ok := strings.CutPrefix(path, root+"/")
	if !ok {
		return 0, false
	}
	hash, leaf, ok := strings.Cut(rel, "/")
	if !ok || len(hash) != 16 || !allBytes(hash, isHexLower) {
		return 0, false
	}
	if isSharedLeaf(leaf) {
		return leafShared, true
	}
	digits, prefixed := strings.CutPrefix(leaf, "job-")
	if digits == "" {
		return 0, false
	}
	return leafJob, allBytes(digits, func(c byte) bool { return isDigit(c) || (c == '-' && prefixed) })
}

func selectGC(hs handshake, policy gcPolicy) []string {
	lowDisk := hs.HasDisk && hs.DiskTotal > 0 && hs.DiskFree*100 < hs.DiskTotal*lowDiskDefault
	kindOf := func(d remoteDir) (leafKind, bool) { return leafOf(hs.Root, d.Path) }
	var picked []string
	for _, d := range hs.Dirs {
		if d.Locked || d.Busy || d.Path == hs.Dir {
			continue
		}
		kind, ok := kindOf(d)
		switch {
		case !ok:
		case kind == leafShared && !lowDisk:
			if d.IdleSecs >= policy.SharedIdleSecs {
				picked = append(picked, d.Path)
			}
		default:
			if d.IdleSecs >= orphanIdleSecs {
				picked = append(picked, d.Path)
			}
		}
	}
	if policy.MaxShared > 0 {
		ownLeaf := ""
		if i := strings.LastIndexByte(hs.Dir, '/'); i >= 0 {
			ownLeaf = hs.Dir[i+1:]
		}
		isShared := func(d remoteDir) bool {
			k, ok := kindOf(d)
			return ok && k == leafShared
		}
		total := 0
		gone := 0
		for _, d := range hs.Dirs {
			if isShared(d) {
				total++
				if slices.Contains(picked, d.Path) {
					gone++
				}
			}
		}
		if isSharedLeaf(ownLeaf) {
			total++
		}
		kept := max(total-gone, 0)
		if kept > policy.MaxShared {
			var extra []remoteDir
			for _, d := range hs.Dirs {
				if isShared(d) && !d.Locked && !d.Busy && d.Path != hs.Dir && d.IdleSecs >= orphanIdleSecs && !slices.Contains(picked, d.Path) {
					extra = append(extra, d)
				}
			}
			slices.SortStableFunc(extra, func(a, b remoteDir) int { return cmp.Compare(b.IdleSecs, a.IdleSecs) })
			for _, d := range extra[:min(kept-policy.MaxShared, len(extra))] {
				picked = append(picked, d.Path)
			}
		}
	}
	return picked
}
