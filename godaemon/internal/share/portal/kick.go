package portal

import "sync"

const kickBuffer = 64

type kickSub struct {
	ch     chan string
	lagged bool
}

var (
	kickMu   sync.Mutex
	kickSubs = map[*kickSub]struct{}{}
)

func Kick(botID string) {
	kickMu.Lock()
	defer kickMu.Unlock()
	for s := range kickSubs {
		select {
		case s.ch <- botID:
		default:
			s.lagged = true
		}
	}
}

func subscribeKicks() *kickSub {
	s := &kickSub{ch: make(chan string, kickBuffer)}
	kickMu.Lock()
	kickSubs[s] = struct{}{}
	kickMu.Unlock()
	return s
}

func (s *kickSub) takeLagged() bool {
	kickMu.Lock()
	defer kickMu.Unlock()
	l := s.lagged
	s.lagged = false
	return l
}

func (s *kickSub) close() {
	kickMu.Lock()
	delete(kickSubs, s)
	kickMu.Unlock()
}

func kickSubscribers() int {
	kickMu.Lock()
	defer kickMu.Unlock()
	return len(kickSubs)
}
