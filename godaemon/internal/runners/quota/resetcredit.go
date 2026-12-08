package quota

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const CreditConsumeMethod = "account/rateLimitResetCredit/consume"

const ResumeText = "額度已重置，請繼續剛才的工作。"

type Outcome int

const (
	OutcomeReset Outcome = iota
	OutcomeNothingToReset
	OutcomeNoCredit
	OutcomeAlreadyRedeemed
)

func (o Outcome) String() string {
	switch o {
	case OutcomeReset:
		return "reset"
	case OutcomeNothingToReset:
		return "nothingToReset"
	case OutcomeNoCredit:
		return "noCredit"
	case OutcomeAlreadyRedeemed:
		return "alreadyRedeemed"
	}
	return ""
}

var ErrUnexpectedOutcome = errors.New("unexpected reset-credit outcome")

func ParseOutcome(v map[string]any) (Outcome, error) {
	s, _ := v["outcome"].(string)
	switch s {
	case "reset":
		return OutcomeReset, nil
	case "nothingToReset":
		return OutcomeNothingToReset, nil
	case "noCredit":
		return OutcomeNoCredit, nil
	case "alreadyRedeemed":
		return OutcomeAlreadyRedeemed, nil
	}
	return 0, fmt.Errorf("%w %q", ErrUnexpectedOutcome, s)
}

func PickCredit(rc *qm.ResetCredits, wanted *string) *qm.ResetCredit {
	if wanted != nil {
		for i := range rc.Credits {
			c := &rc.Credits[i]
			if c.Status == "available" && c.ID == *wanted {
				return c
			}
		}
		return nil
	}
	var best *qm.ResetCredit
	var bestKey int64
	for i := range rc.Credits {
		c := &rc.Credits[i]
		if c.Status != "available" {
			continue
		}
		if k := expiryKey(c.ExpiresAt); best == nil || k < bestKey {
			best, bestKey = c, k
		}
	}
	return best
}

func expiryKey(at *string) int64 {
	if at == nil {
		return math.MaxInt64
	}
	t, ok := parseUTC(*at)
	if !ok {
		return math.MaxInt64
	}
	return t.Unix()
}

func NewIdempotencyKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
