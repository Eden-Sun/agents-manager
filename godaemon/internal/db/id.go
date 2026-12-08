package db

import (
	"crypto/rand"
	"sync"
	"time"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var (
	ulidState struct {
		sync.Mutex
		ms      uint64
		entropy [10]byte
	}
	clockMu sync.RWMutex
	nowFunc = time.Now
)

func SetNowFunc(fn func() time.Time) func() {
	clockMu.Lock()
	prev := nowFunc
	if fn == nil {
		nowFunc = time.Now
	} else {
		nowFunc = fn
	}
	clockMu.Unlock()
	return func() {
		clockMu.Lock()
		nowFunc = prev
		clockMu.Unlock()
	}
}

func currentNow() time.Time {
	clockMu.RLock()
	fn := nowFunc
	clockMu.RUnlock()
	return fn()
}

func Now() string {
	return currentNow().UTC().Format("2006-01-02T15:04:05.000Z")
}

func NewULID() string {
	ulidState.Lock()
	defer ulidState.Unlock()
	ms := uint64(currentNow().UnixMilli())
	if ms > ulidState.ms || !incrementEntropy(&ulidState.entropy) {
		ulidState.ms = ms
		_, _ = rand.Read(ulidState.entropy[:])
	}
	return encodeULID(ulidState.ms, ulidState.entropy)
}

func incrementEntropy(e *[10]byte) bool {
	for i := len(e) - 1; i >= 0; i-- {
		e[i]++
		if e[i] != 0 {
			return true
		}
	}
	return false
}

func encodeULID(ms uint64, entropy [10]byte) string {
	var raw [16]byte
	for i := 0; i < 6; i++ {
		raw[i] = byte(ms >> (40 - 8*i))
	}
	copy(raw[6:], entropy[:])
	var out [26]byte
	var acc uint32
	bits, n := 2, 0
	for _, b := range raw {
		acc = acc<<8 | uint32(b)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out[n] = crockford[(acc>>bits)&31]
			n++
		}
	}
	return string(out[:])
}
