package meeting

import (
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	SpeakOff    = "off"
	SpeakCalled = "called"
	SpeakFree   = "free"

	callWait    = time.Second
	restWait    = 200 * time.Millisecond
	restPause   = 1200 * time.Millisecond
	restLongest = 30 * time.Second
	answerPause = 500 * time.Millisecond
	wordPause   = 300 * time.Millisecond
	lateCaption = 300 * time.Millisecond
	matchWait   = 1500 * time.Millisecond
	answerStale = 10 * time.Second

	frameTime   = 20 * time.Millisecond
	heldFrames  = 100
	leadFrames  = 2
	calmFrames  = 5
	keptAnswers = 5
	heldLongest = 2 * time.Second
	loudFrames  = 5
	loudLevel   = 60
	notCounted  = -1 << 30
)

type voiceState int

const (
	dropping voiceState = iota
	holding
	playing
)

const (
	whyCalled   = "called"
	whyFollowUp = "follow_up"
	whyFree     = "free"
	whyUncalled = "not_called"
	whyOff      = "off"
	whyNotice   = "notice"
)

type spoken struct {
	onset, end time.Time
	frames     int
	why        string
}

type answer struct {
	heard bool
	turn  int
	end   time.Time
}

type waitingCaption struct {
	Caption
	until time.Time
}

type voice struct {
	name     nameMatcher
	mode     string
	state    voiceState
	held     []Frame
	sure     int
	quiet    int
	lead     []Frame
	onset    time.Time
	until    time.Time
	lastLoud time.Time
	rest     bool
	late     bool
	named    bool
	hushed   bool
	muting   bool
	why      string
	spoken   spoken
	turn     int
	turnAt   int
	loud     int
	noted    bool
	last     *answer
	answers  []*answer
	fresh    bool
	waiting  []waitingCaption
}

func newVoice(name nameMatcher) *voice { return &voice{name: name, mode: SpeakOff, fresh: true} }

func audible(f *Frame) bool {
	for i := 0; i < len(f); i += 2 {
		if x := int(int16(uint16(f[i]) | uint16(f[i+1])<<8)); x >= loudLevel || x <= -loudLevel {
			return true
		}
	}
	return false
}

func (v *voice) set(mode string, now time.Time) {
	if v.mode == mode {
		return
	}
	v.mode = mode
	switch mode {
	case SpeakOff:
		v.state, v.held, v.sure, v.lead, v.named = dropping, nil, 0, nil, false
	case SpeakFree:
		if v.fresh {
			return
		}
		if v.state == holding || v.state == dropping && now.Sub(v.lastLoud) < wordPause {
			if v.last != nil && v.noted {
				v.last.heard = true
			}
			v.lead = nil
			v.play(whyFree)
		}
	}
}

func (v *voice) restart(now time.Time) {
	v.flush()
	mode := v.mode
	v.set(SpeakOff, now)
	v.lastLoud, v.fresh = time.Time{}, true
	v.set(mode, now)
}

func (v *voice) play(why string) {
	v.state, v.why, v.named, v.turnAt = playing, why, false, v.turn
}

func (v *voice) drop() {
	v.state, v.named, v.turnAt = dropping, false, v.turn
	v.held = v.held[:v.sure]
}

func (v *voice) begin(now time.Time) {
	pause := now.Sub(v.lastLoud)
	if v.state == holding {
		if until, longest := now.Add(callWait), v.onset.Add(heldLongest); !v.rest {
			v.until = until
			if longest.Before(until) {
				v.until = longest
			}
		}
		return
	}
	rest := v.state == playing && v.turn == v.turnAt && pause < restLongest
	v.flush()
	v.onset, v.loud, v.noted = now, 0, false
	v.sure = len(v.held)
	v.held = append(v.held, v.lead...)
	v.lead = nil
	v.muting = v.mode == SpeakCalled && (v.hushed && !(rest && pause < restPause) || v.muting && pause < restPause)
	switch {
	case v.mode == SpeakOff:
		v.drop()
	case v.mode == SpeakFree && !v.fresh:
		v.play(whyFree)
	case v.muting:
		v.state, v.turnAt, v.held = dropping, v.turn, v.held[:v.sure]
	case v.named:
		v.play(whyCalled)
	default:
		v.state, v.rest, v.late, v.until = holding, rest, pause >= restPause, now.Add(callWait)
		if rest && pause < restPause {
			v.until = now.Add(restWait)
		}
	}
}

func (v *voice) next(in *Frame, now time.Time) (out Frame) {
	if audible(in) {
		pause := wordPause
		if v.state == playing {
			pause = answerPause
		}
		if now.Sub(v.lastLoud) >= pause {
			v.begin(now)
		}
		v.lastLoud = now
		v.loud++
		if v.spoken.frames == 0 {
			v.spoken.onset = now
		}
		v.spoken.end = now
		v.spoken.frames++
	}
	if v.state == holding && !now.Before(v.until) {
		if v.rest {
			why := v.why
			if v.late {
				why = whyFollowUp
			}
			v.play(why)
		} else {
			v.drop()
		}
	}
	v.note(now)
	v.tally(now)
	if v.state == dropping && v.mode == SpeakFree && !v.fresh {
		return *in
	}
	if v.state == dropping {
		v.lead = append(v.lead, *in)
		v.lead = v.lead[max(0, len(v.lead)-leadFrames):]
	} else {
		v.held = append(v.held, *in)
		if len(v.held)-v.sure > heldFrames {
			v.held = slices.Delete(v.held, v.sure, v.sure+1)
		}
	}
	for (v.state == playing || v.sure > 0) && len(v.held) > 0 {
		out = v.held[0]
		v.held = v.held[1:]
		v.sure = max(0, v.sure-1)
		if audible(&out) {
			v.quiet = 0
			break
		}
		if v.quiet++; v.quiet <= calmFrames || len(v.held) == 0 {
			break
		}
	}
	return out
}

func (v *voice) tally(now time.Time) {
	if v.spoken.frames == 0 {
		return
	}
	if now.Sub(v.lastLoud) >= restPause && v.state != holding {
		v.flush()
		return
	}
	switch {
	case v.state == playing:
		v.spoken.why = v.why
	case v.spoken.why != "":
	case v.mode == SpeakOff:
		v.spoken.why = whyOff
	case v.muting:
		v.spoken.why = whyNotice
	}
}

func (v *voice) flush() {
	said := v.spoken
	v.spoken = spoken{}
	if said.frames < loudFrames {
		return
	}
	played := said.why == whyCalled || said.why == whyFollowUp || said.why == whyFree
	if said.why == "" {
		said.why = whyUncalled
	}
	slog.Info("meeting: answer", "played", played, "reason", said.why, "duration_ms", (said.end.Sub(said.onset) + frameTime).Milliseconds())
}

func calledBesideIntro(m nameMatcher, name, text string) bool {
	before, after, found := strings.Cut(text, "名字是")
	if !found {
		return false
	}
	if at := strings.LastIndex(before, "在"); at >= 0 {
		before = before[:at]
	} else {
		before = ""
	}
	said := []rune(after)
	skip := min(len(said), len([]rune(name)))
	if end := slices.IndexFunc(said, unicode.IsPunct); end >= 0 && end <= skip+1 {
		skip = end + 1
	}
	return m.in(before) || m.in(string(said[skip:]))
}

func (v *voice) echo() {
	v.turn++
	v.named, v.rest = false, false
}

func (v *voice) hush(on bool) {
	v.hushed = on
}

func (v *voice) note(now time.Time) {
	if v.fresh || v.state == holding || v.loud < loudFrames {
		return
	}
	heard := v.state == playing
	if !v.noted {
		v.noted = true
		if v.last == nil || v.last.turn != v.turnAt || v.last.heard != heard {
			v.last = &answer{heard: heard, turn: v.turnAt}
			v.answers = append(v.answers, v.last)
			v.answers = v.answers[max(0, len(v.answers)-keptAnswers):]
		}
	}
	if v.lastLoud.Equal(now) {
		v.last.end = now
	}
}

func (v *voice) user(text string, now time.Time) {
	if v.state == playing && now.Sub(v.onset) < lateCaption {
		return
	}
	v.turn++
	if v.fresh {
		v.fresh = false
		if v.state == dropping {
			v.loud = notCounted
		}
	}
	v.named = v.mode != SpeakOff && (v.named || v.name.in(text))
	if v.state != holding {
		return
	}
	if v.mode == SpeakFree {
		v.play(whyFree)
		return
	}
	if v.named {
		v.play(whyCalled)
		return
	}
	v.rest = false
	if until := v.onset.Add(callWait); v.until.Before(until) {
		v.until = until
	}
}

func (v *voice) claude(c Caption, now time.Time) {
	v.waiting = append(v.waiting, waitingCaption{c, now.Add(matchWait)})
}

func (v *voice) judged(now time.Time, all bool) []Caption {
	var out []Caption
	for len(v.waiting) > 0 {
		c := v.waiting[0]
		if !all && (v.state == holding || len(v.answers) == 0 && now.Before(c.until)) {
			break
		}
		for len(v.answers) > 1 && now.Sub(v.answers[0].end) > answerStale {
			v.answers = v.answers[1:]
		}
		heard := v.mode != SpeakOff
		if len(v.answers) > 0 {
			heard = v.answers[0].heard
			v.answers = v.answers[1:]
		} else if v.last != nil {
			heard = v.last.heard
		}
		c.Unheard = !heard
		out = append(out, c.Caption)
		v.waiting = v.waiting[1:]
	}
	return out
}
