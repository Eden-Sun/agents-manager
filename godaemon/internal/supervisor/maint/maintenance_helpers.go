package maint

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

var Resources = []string{"rebuild", "restart"}

var Exclusive = []string{"restart"}

const DaemonSwapActor = "service(daemon-swap)"

const (
	EscalateAfterMins     int64  = 1
	EscalateBehindCommits uint64 = 3
	EscalateEnv                  = "AM_MAINTENANCE_ESCALATE_MINS"
	DefaultTTLSecs        int64  = 900
	MaxTTLSecs            int64  = 3600
	ReleasedReason               = "lease released"
	ForceReleasedReason          = "lease force-released"
)

func ParseEscalateMins(raw string, set bool) int64 {
	if !set {
		return EscalateAfterMins
	}
	m, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || m <= 0 {
		return EscalateAfterMins
	}
	return m
}

func EscalateAfterSecs() int64 {
	raw, set := os.LookupEnv(EscalateEnv)
	return ParseEscalateMins(raw, set) * 60
}

func WaitedSecs(since, now string) int64 {
	a, okA := rstime.ParseRFC3339(since)
	b, okB := rstime.ParseRFC3339(now)
	if !okA || !okB {
		return 0
	}
	n := int64(b.Instant.Sub(a.Instant) / time.Second)
	if n < 0 {
		return 0
	}
	return n
}

func BehindEscalates(codeCommits uint64) bool {
	return codeCommits >= EscalateBehindCommits
}

func ValidCommit(c string) bool {
	if len(c) < 7 || len(c) > 64 {
		return false
	}
	for i := 0; i < len(c); i++ {
		ch := c[i]
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f' || ch >= 'A' && ch <= 'F') {
			return false
		}
	}
	return true
}

func LeaseDeadline(requested string, approvalExpiresAt *string) string {
	if approvalExpiresAt != nil && cmpTS(*approvalExpiresAt, requested) < 0 {
		return *approvalExpiresAt
	}
	return requested
}

func RequestHash(requestID string) string {
	sum := sha256.Sum256([]byte(requestID))
	return hex.EncodeToString(sum[:])
}

func ExcludeFromQuiet(exclude []string, self *string) *string {
	if self == nil {
		return nil
	}
	for _, id := range exclude {
		if id == *self {
			me := *self
			return &me
		}
	}
	return nil
}
