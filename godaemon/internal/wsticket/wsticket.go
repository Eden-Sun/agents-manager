package wsticket

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"sync"
	"time"
)

type Purpose string

const (
	PurposeWS    Purpose = "ws"
	PurposeShell Purpose = "shell"
	PurposeVoice Purpose = "voice"
	PurposeCall  Purpose = "voice_call"
)

const (
	TTL        = 30 * time.Second
	MaxTickets = 1024
)

var ErrFull = errors.New("wsticket: ticket store is full")
var ErrInvalidBinding = errors.New("wsticket: invalid purpose or target")

type Binding struct {
	Purpose Purpose
	BotID   string
	Host    string
	PaneID  string
}

type Ticket struct {
	Purpose       Purpose
	PrincipalKind string
	PrincipalID   string
	BotID         string
	Host          string
	PaneID        string
	Token         string
	ExpiresAt     time.Time
}

type Store struct {
	mu   sync.Mutex
	byID map[string]Ticket
	now  func() time.Time
	ttl  time.Duration
	max  int
}

func New() *Store {
	return &Store{byID: map[string]Ticket{}, now: time.Now, ttl: TTL, max: MaxTickets}
}

func (b Binding) valid() bool {
	switch b.Purpose {
	case PurposeWS:
		return true
	case PurposeShell:
		return b.Host != "" && b.PaneID != ""
	case PurposeVoice, PurposeCall:
		return b.BotID != ""
	default:
		return false
	}
}

func (s *Store) Mint(b Binding, principalKind, principalID, token string) (string, error) {
	if !b.valid() {
		return "", ErrInvalidBinding
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	id := base64.RawURLEncoding.EncodeToString(raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeExpiredLocked()
	if len(s.byID) >= s.max {
		return "", ErrFull
	}
	s.byID[id] = Ticket{
		Purpose:       b.Purpose,
		PrincipalKind: principalKind,
		PrincipalID:   principalID,
		BotID:         b.BotID,
		Host:          b.Host,
		PaneID:        b.PaneID,
		Token:         token,
		ExpiresAt:     s.now().Add(s.ttl),
	}
	return id, nil
}

func (s *Store) Redeem(id string, b Binding) (Ticket, bool) {
	if id == "" {
		return Ticket{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.byID[id]
	if !ok {
		return Ticket{}, false
	}
	delete(s.byID, id)
	if s.now().After(t.ExpiresAt) || t.Purpose != b.Purpose {
		return Ticket{}, false
	}
	switch b.Purpose {
	case PurposeWS:
	case PurposeShell:
		if t.Host != b.Host || t.PaneID != b.PaneID {
			return Ticket{}, false
		}
	case PurposeVoice, PurposeCall:
		if t.BotID != b.BotID {
			return Ticket{}, false
		}
	}
	return t, true
}

func (s *Store) purgeExpiredLocked() {
	now := s.now()
	for id, t := range s.byID {
		if now.After(t.ExpiresAt) {
			delete(s.byID, id)
		}
	}
}
