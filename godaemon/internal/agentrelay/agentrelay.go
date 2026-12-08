package agentrelay

import (
	"crypto/subtle"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	DaemonSender = "daemon"
	ShareSender  = "share"
)

const (
	ttl          = 300 * time.Second
	minMatch     = 12
	maxTextChars = 4000
	maxPerSender = 64
	maxPending   = 1024
)

func CtEq(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

type pending struct {
	host       ports.HostID
	fromBot    ports.BotID
	runID      ports.RunID
	deliveryID string
	claimed    bool
	text       string
	fromTurn   *string
	at         ports.MonoTime
}

type Relayed struct {
	FromBot  ports.BotID
	FromTurn *string
}

type Store struct {
	clock ports.Clock
	mu    sync.Mutex
	list  []pending
}

func New(clock ports.Clock) *Store { return &Store{clock: clock} }

func norm(s string) []rune {
	return []rune(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s))
}

func SamePrompt(pendingText, echo string) bool {
	a, b := norm(pendingText), norm(echo)
	n := min(len(a), len(b))
	if n < minMatch {
		return len(a) > 0 && slices.Equal(a, b)
	}
	return slices.Equal(a[:n], b[:n])
}

func (s *Store) expire() {
	s.list = slices.DeleteFunc(s.list, func(p pending) bool { return s.clock.Since(p.at) >= ttl })
}

func (s *Store) Announce(host ports.HostID, fromBot ports.BotID, runID ports.RunID, text string, fromTurn *string) {
	s.AnnounceDelivery(host, fromBot, runID, db.NewULID(), text, fromTurn)
}

func (s *Store) AnnounceDelivery(host ports.HostID, fromBot ports.BotID, runID ports.RunID, deliveryID, text string, fromTurn *string) bool {
	if fromBot == "" || runID == "" || deliveryID == "" || strings.TrimSpace(text) == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	sent := 0
	for _, p := range s.list {
		if p.host == host && p.fromBot == fromBot && p.deliveryID == deliveryID {
			return false
		}
		if p.fromBot == fromBot {
			sent++
		}
	}
	if sent >= maxPerSender {
		i := slices.IndexFunc(s.list, func(p pending) bool { return p.fromBot == fromBot })
		s.list = slices.Delete(s.list, i, i+1)
	}
	if len(s.list) >= maxPending {
		s.list = slices.Delete(s.list, 0, 1)
	}
	if r := []rune(text); len(r) > maxTextChars {
		text = string(r[:maxTextChars])
	}
	s.list = append(s.list, pending{host: host, fromBot: fromBot, runID: runID, deliveryID: deliveryID, text: text, fromTurn: fromTurn, at: s.clock.MonoNow()})
	return true
}

func (s *Store) ClaimRelayed(host ports.HostID, runID ports.RunID, echo string) (Relayed, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	for i := range s.list {
		p := &s.list[i]
		if !p.claimed && p.host == host && p.runID == runID && SamePrompt(p.text, echo) {
			p.claimed = true
			return Relayed{FromBot: p.fromBot, FromTurn: p.fromTurn}, true
		}
	}
	return Relayed{}, false
}

func (s *Store) Claim(host ports.HostID, runID ports.RunID, echo string) (ports.BotID, bool) {
	r, ok := s.ClaimRelayed(host, runID, echo)
	return r.FromBot, ok
}
