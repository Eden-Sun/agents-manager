package admin

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	RFSVersionTag = "AM_RFS1"
	RFSDoneTag    = "AM_RFS_DONE"
	ShareLsof     = "/usr/sbin/lsof"
	fallbackLsof  = "/usr/bin/lsof"
)

func shQuote(s string) string { return hosts.SHQuote(s) }

func fileIdentityHelpersWithPaths(lsofPath, fallback string) string {
	return strings.NewReplacer("__AM_LSOF_PATH__", shQuote(lsofPath), "__AM_LSOF_FALLBACK__", shQuote(fallback)).Replace(tplFileIdentityHelpers)
}

func fileIdentityHelpers(lsofPath string) string {
	return fileIdentityHelpersWithPaths(lsofPath, fallbackLsof)
}

func hexBytes(hex string) []byte {
	out := []byte{}
	for i := 0; i < len(hex)/2; i++ {
		v, err := strconv.ParseUint(hex[i*2:i*2+2], 16, 8)
		if err != nil {
			continue
		}
		out = append(out, byte(v))
	}
	return out
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func RemoteOutboxDir(home, instance string, hasInstance bool, botID string) (string, bool) {
	if botID == "" || !strings.HasPrefix(home, "/") || hasControl(home) {
		return "", false
	}
	for i := 0; i < len(botID); i++ {
		c := botID[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return "", false
		}
	}
	parts := []string{}
	for _, part := range strings.Split(home, "/") {
		if part == "" {
			continue
		}
		if part == "." || part == ".." {
			return "", false
		}
		parts = append(parts, part)
	}
	prefix := ""
	if len(parts) > 0 {
		prefix = "/" + strings.Join(parts, "/")
	}
	return prefix + "/" + hosts.RemoteRootFor(instance, hasInstance) + "/outbox/" + botID, true
}

func FileIdentityHelpers(lsofPath string) string { return fileIdentityHelpers(lsofPath) }

func FileIdentityHelpersWithPaths(lsofPath, fallback string) string {
	return fileIdentityHelpersWithPaths(lsofPath, fallback)
}
