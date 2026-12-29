package voicecall

import (
	"sync"
	"time"
)

type step int

const (
	stepChecks step = iota
	stepAudio
	stepComposer
	stepLock
	stepTyped
	stepFooter
	stepOpened
	stepListening
	stepIntroduced
	stepCueStart
	stepCueEnd
	stepBotSound
	stepCount
)

var stepNames = [stepCount]string{"checks_ms", "audio_ms", "composer_ms", "lock_ms", "typed_ms", "footer_ms", "opened_ms", "listening_ms", "introduced_ms", "cue_start_ms", "cue_end_ms", "first_bot_sound_ms"}

const maxClientMillis = 10 * 60 * 1000

type trace struct {
	mu     sync.Mutex
	start  time.Time
	at     [stepCount]int64
	seen   [stepCount]bool
	client [3]int64
	told   bool
	waited int64
}

func (t *trace) mark(s step) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.seen[s] {
		t.seen[s], t.at[s] = true, time.Since(t.start).Milliseconds()
	}
}

func (t *trace) phone(waited time.Duration, mic, ticket, socket *int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.waited = waited.Milliseconds()
	ok := func(v *int64) bool { return v != nil && *v >= 0 && *v <= maxClientMillis }
	if ok(mic) && ok(ticket) && ok(socket) {
		t.client, t.told = [3]int64{*mic, *ticket, *socket}, true
	}
}

func (t *trace) attrs() []any {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []any{"start_wait_ms", t.waited}
	for s, name := range stepNames {
		if t.seen[s] {
			out = append(out, name, t.at[s])
		}
	}
	if t.told {
		out = append(out, "phone_mic_ms", t.client[0], "phone_ticket_ms", t.client[1], "phone_socket_ms", t.client[2])
	}
	return out
}

func (c *Call) Phone(waited time.Duration, mic, ticket, socket *int64) {
	c.trace.phone(waited, mic, ticket, socket)
}

func (c *Call) Steps() []any { return c.trace.attrs() }
