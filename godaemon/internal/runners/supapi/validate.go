package supapi

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	maxOwnershipEntries = 64
	maxOwnershipChars   = 1000
	maxNoteChars        = 8000
	maxLabelChars       = 200
	maxRequestIDLen     = 200
	maxHandoffBytes     = 64 * 1024
	maxProvableChars    = delivery.MaxProvableChars
)

var maintenanceResources = []string{"rebuild", "restart"}

func bounded(label, value string, max int) error {
	chars := utf8.RuneCountInString(value)
	if chars > max {
		return bad(fmt.Sprintf("%s is too long (%d chars; max %d)", label, chars, max))
	}
	return nil
}

func boundedOwnership(ownership []string) error {
	if len(ownership) > maxOwnershipEntries {
		return bad(fmt.Sprintf("ownership has %d entries; max %d", len(ownership), maxOwnershipEntries))
	}
	for _, o := range ownership {
		if err := bounded("an ownership entry", o, maxOwnershipChars); err != nil {
			return err
		}
	}
	return nil
}

func validateRequestID(label, s string) (string, error) {
	t := strings.TrimSpace(s)
	ok := t != "" && len(t) <= maxRequestIDLen
	for i := 0; ok && i < len(t); i++ {
		c := t[i]
		ok = (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == ':' || c == '-'
	}
	if !ok {
		return "", bad(fmt.Sprintf("%s must be 1..=%d chars of [A-Za-z0-9._:-]", label, maxRequestIDLen))
	}
	if strings.HasPrefix(t, turnctl.SendNowRequestPrefix) {
		return "", bad(label + " uses a reserved daemon prefix")
	}
	return t, nil
}

func validCommit(c string) bool {
	if len(c) < 7 || len(c) > 64 {
		return false
	}
	for i := 0; i < len(c); i++ {
		b := c[i]
		if !((b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')) {
			return false
		}
	}
	return true
}

func decisionActor(verified *store.Role, claimed *string) string {
	if verified != nil {
		return store.SupervisorID + ":" + verified.AsStr()
	}
	if claimed != nil {
		if c := strings.TrimSpace(*claimed); c != "" {
			return "user(" + takeRunes(c, 64) + ")"
		}
	}
	return "user"
}

func takeRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

func trimmedNonEmpty(p *string) (string, bool) {
	if p == nil {
		return "", false
	}
	t := strings.TrimSpace(*p)
	return t, t != ""
}

func truthy(p *string) bool {
	if p == nil {
		return false
	}
	switch *p {
	case "1", "true", "yes":
		return true
	}
	return false
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func strOrNil(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func clamp(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
