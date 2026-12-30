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
	stepLineStart
	stepLineEnd
	stepSpeaking
	stepBotSound
	stepCount
)

var stepNames = [stepCount]string{"checks_ms", "audio_ms", "composer_ms", "lock_ms", "typed_ms", "footer_ms", "opened_ms", "listening_ms", "introduced_ms", "line_start_ms", "line_end_ms", "speaking_ms", "first_bot_sound_ms"}

const maxClientMillis = 10 * 60 * 1000

type trace struct {
	mu     sync.Mutex
	start  time.Time
	at     [stepCount]int64
	seen   [stepCount]bool
	client [3]int64
	told   bool
	waited int64
	before int64
}

func (t *trace) mark(s step) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.seen[s] {
		t.seen[s], t.at[s] = true, time.Since(t.start).Milliseconds()
	}
}

func (t *trace) marked(s step) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.seen[s]
}

func (t *trace) phone(received time.Time, waited time.Duration, mic, ticket, socket *int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.waited = waited.Milliseconds()
	t.before = max(0, t.start.Sub(received).Milliseconds())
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
		for _, tap := range []struct {
			name string
			step step
		}{{"tap_to_sound_ms", stepBotSound}, {"tap_to_line_ms", stepLineStart}} {
			if t.seen[tap.step] {
				out = append(out, tap.name, max(t.client[0], t.client[2])+t.before+t.at[tap.step])
			}
		}
	}
	return out
}

func (c *Call) Phone(received time.Time, waited time.Duration, mic, ticket, socket *int64) {
	c.trace.phone(received, waited, mic, ticket, socket)
}

func (c *Call) Steps() []any { return c.trace.attrs() }
