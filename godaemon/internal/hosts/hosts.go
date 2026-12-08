package hosts

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

const RemoteRoot = ".config/agents-manager"

type HostCfg struct {
	Name          string
	SSH           string
	SSHPort       uint16
	SSHOpts       []string
	HerdrSession  string
	RemotePath    string
	DaemonURL     *string
	SharedSession bool
}

type Fence interface {
	Generation() uint64
	TargetEpoch() (int64, bool)
}

func RemoteRootFor(slug string, hasSlug bool) string {
	if hasSlug {
		return RemoteRoot + "/instances/" + slug
	}
	return RemoteRoot
}

func CfgDiffers(a, b HostCfg) bool {
	return a.SSH != b.SSH ||
		a.SSHPort != b.SSHPort ||
		!slices.Equal(a.SSHOpts, b.SSHOpts) ||
		a.HerdrSession != b.HerdrSession ||
		a.RemotePath != b.RemotePath ||
		!equalOptString(a.DaemonURL, b.DaemonURL)
}

func equalOptString(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

const (
	fnvOffset = 0xcbf29ce484222325
	fnvPrime  = 0x100000001b3
)

func TargetEpoch(cfg HostCfg) int64 {
	h := uint64(fnvOffset)
	feed := func(b []byte) {
		for _, c := range b {
			h ^= uint64(c)
			h *= fnvPrime
		}
	}
	feed([]byte(cfg.SSH))
	feed([]byte{0})
	feed([]byte(strconv.Itoa(int(cfg.SSHPort))))
	feed([]byte{0})
	feed([]byte(cfg.HerdrSession))
	feed([]byte{0})
	return int64(h & (1<<63 - 1))
}

func ParseSSHConnection(value string) (netip.Addr, bool) {
	fields := strings.Fields(value)
	if len(fields) != 4 {
		return netip.Addr{}, false
	}
	source, err := netip.ParseAddr(fields[0])
	if err != nil || source.Zone() != "" || source.IsUnspecified() {
		return netip.Addr{}, false
	}
	sourcePort, err := strconv.ParseUint(fields[1], 10, 16)
	if err != nil || sourcePort == 0 {
		return netip.Addr{}, false
	}
	dest, err := netip.ParseAddr(fields[2])
	if err != nil || dest.Zone() != "" {
		return netip.Addr{}, false
	}
	destPort, err := strconv.ParseUint(fields[3], 10, 16)
	if err != nil || destPort == 0 {
		return netip.Addr{}, false
	}
	return source, true
}
