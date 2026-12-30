package voicecall

import (
	"encoding/binary"
	"math"
	"slices"
	"time"
)

const (
	userVoicePeak   = 1200
	userMaybePeak   = userVoicePeak / 2
	userVoiceWithin = 100 * time.Millisecond
	cueBefore       = 2 * time.Second
	duckHold        = 200 * time.Millisecond

	cueGain  = 0.75
	cueDuck  = 0.25
	fullPeak = math.MaxInt16
)

type greetPhase uint8

const (
	greetEligible greetPhase = iota
	greetCancelled
	greetPlaying
	greetFinished
)

type greetGate struct {
	phase     greetPhase
	frames    [][]byte
	next      int
	proven    int
	ambiguous bool
	duckUntil time.Time
	loud      [2]time.Time
	before    time.Time
	after     time.Time
	overlap   int
	counted   int
	dropped   bool
}

func (g *greetGate) load(frames [][]byte) { g.frames = frames }

func (g *greetGate) cancel() {
	if g.phase == greetEligible || g.phase == greetPlaying && g.next < len(g.frames) {
		g.dropped = true
	}
	switch g.phase {
	case greetEligible:
		g.phase = greetCancelled
	case greetPlaying:
		g.phase = greetFinished
	case greetCancelled, greetFinished:
	}
}

func (g *greetGate) heard(frame []byte, now time.Time) {
	peak := framePeak(frame)
	if peak < userMaybePeak {
		return
	}
	g.duckUntil = now.Add(duckHold)
	switch g.phase {
	case greetEligible:
		g.before = now
	case greetPlaying:
		g.ambiguous = true
		if g.next >= len(g.frames) {
			g.countOverlap()
		}
	case greetFinished:
		if g.after.IsZero() {
			g.after = now
		}
	case greetCancelled:
	}
	if peak < userVoicePeak {
		return
	}
	third := !g.loud[0].IsZero() && now.Sub(g.loud[0]) <= userVoiceWithin
	g.loud[0], g.loud[1] = g.loud[1], now
	if third {
		g.cancel()
	}
}

func (g *greetGate) countOverlap() {
	if g.counted != g.next {
		g.counted = g.next
		g.overlap++
	}
}

func (g *greetGate) start() bool {
	if g.phase != greetEligible || len(g.frames) == 0 {
		return false
	}
	g.phase = greetPlaying
	return true
}

func (g *greetGate) mix(user []byte, now time.Time) ([]byte, bool) {
	if g.phase != greetPlaying || g.next >= len(g.frames) {
		return user, false
	}
	cue := g.frames[g.next]
	g.next++
	gain := cueGain
	if now.Before(g.duckUntil) || framePeak(user) >= userMaybePeak {
		g.ambiguous, gain = true, cueDuck
		g.countOverlap()
	}
	return mixCue(user, cue, gain), true
}

func (g *greetGate) wrote(proven bool) (complete bool) {
	if proven {
		g.proven++
	}
	if g.next < len(g.frames) {
		return false
	}
	complete = g.phase == greetPlaying && g.proven == len(g.frames) && !g.ambiguous
	g.cancel()
	return complete
}

func (g *greetGate) label() string {
	if len(g.frames) == 0 {
		return ""
	}
	if 2*g.proven >= len(g.frames) {
		return GreetSent
	}
	switch g.phase {
	case greetEligible, greetPlaying:
		return GreetPending
	case greetCancelled, greetFinished:
	}
	return GreetSkipped
}

func framePeak(frame []byte) (peak int) {
	for i := 0; i+1 < len(frame); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(frame[i:])))
		peak = max(peak, v, -v)
	}
	return peak
}

func mixCue(user, cue []byte, gain float64) []byte {
	if loudest := framePeak(cue); loudest > 0 {
		gain = min(gain, float64(max(0, fullPeak-framePeak(user)))/float64(loudest))
	}
	out := slices.Clone(user)
	for i := 0; i+1 < len(out) && i+1 < len(cue); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(user[i:]))) + int(float64(int16(binary.LittleEndian.Uint16(cue[i:])))*gain)
		binary.LittleEndian.PutUint16(out[i:], uint16(int16(min(max(v, math.MinInt16), math.MaxInt16))))
	}
	return out
}
