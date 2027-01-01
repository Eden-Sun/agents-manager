package voicecall

import (
	"log/slog"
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
	stepRuleStart
	stepRuleEnd
	stepRuleAck
	stepSpeaking
	stepBotSound
	stepCount
)

var stepNames = [stepCount]string{"checks_ms", "audio_ms", "composer_ms", "lock_ms", "typed_ms", "footer_ms", "opened_ms", "listening_ms", "introduced_ms", "line_start_ms", "line_end_ms", "rule_start_ms", "rule_end_ms", "rule_reply_ms", "speaking_ms", "first_bot_sound_ms"}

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

func (t *trace) tapToSoundLocked() (int64, bool) {
	if !t.told || !t.seen[stepBotSound] {
		return 0, false
	}
	return max(t.client[0], t.client[2]) + t.before + t.at[stepBotSound], true
}

func (t *trace) tapToSound() (int64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.tapToSoundLocked()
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
		if ms, ok := t.tapToSoundLocked(); ok {
			out = append(out, "tap_to_sound_ms", ms)
		}
		if t.seen[stepLineStart] {
			out = append(out, "tap_to_line_ms", max(t.client[0], t.client[2])+t.before+t.at[stepLineStart])
		}
	}
	return out
}

func (c *Call) Phone(received time.Time, waited time.Duration, mic, ticket, socket *int64) {
	c.trace.phone(received, waited, mic, ticket, socket)
}

const playedMax = 10 * time.Minute

func (c *Call) Played(l *Link, ms int64) {
	c.mu.Lock()
	accept := c.link == l && c.meeting == nil && !c.played && ms >= 0 && ms <= playedMax.Milliseconds()
	c.played = c.played || accept
	c.mu.Unlock()
	if !accept {
		return
	}
	attrs := []any{"call", c.ID, "played_ms", ms}
	if sound, ok := c.trace.tapToSound(); ok {
		attrs = append(attrs, "after_tap_to_sound_ms", ms-sound)
	}
	slog.Info("voice call played", attrs...)
}

func (c *Call) Steps() []any { return c.trace.attrs() }
