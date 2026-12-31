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

	callWait    = 1500 * time.Millisecond
	restWait    = 200 * time.Millisecond
	restPause   = 1200 * time.Millisecond
	restLongest = 30 * time.Second
	answerPause = 500 * time.Millisecond
	wordPause   = 300 * time.Millisecond
	lateCaption = 300 * time.Millisecond
	matchWait   = 1500 * time.Millisecond
	answerStale = 10 * time.Second

	followUpWindow = 15 * time.Second
	followUpCap    = 60 * time.Second
	passWindow     = 15 * time.Second

	frameTime    = 20 * time.Millisecond
	heldFrames   = 100
	leadFrames   = 2
	calmFrames   = 5
	keptAnswers  = 5
	partlyFrames = 25
	heldLongest  = 2 * time.Second
	loudFrames   = 5
	loudLevel    = 60
	notCounted   = -1 << 30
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

	whyFollowUpWindow = "follow_up_window"
	whyPresentation   = "presentation"
	whyQA             = "qa"
	whyRepeat         = "repeat"
)

const (
	presentingPhase = "presenting"
	qaPhase         = "qa"
)

const (
	answerPlayed  = "played"
	answerPartly  = "partly"
	answerDropped = "dropped"
)

func (s voiceState) String() string {
	switch s {
	case holding:
		return "holding"
	case playing:
		return "playing"
	case dropping:
	}
	return "dropping"
}

type take struct {
	onset, end    time.Time
	in, out       int
	queued        int
	why           string
	heldFor       time.Duration
	decided, done bool
	gen           int
	answer        *answer
}

type answer struct {
	heard       bool
	turn        int
	end         time.Time
	id          uint64
	onset       time.Time
	disposition string
	reason      string
	inFrames    int
	outFrames   int
}

type piece struct {
	frame Frame
	take  *take
}

type waitingCaption struct {
	Caption
	until time.Time
}

type judged struct {
	Caption
	answer *answer
}

type voice struct {
	name     nameMatcher
	mode     string
	state    voiceState
	held     []piece
	sure     int
	quiet    int
	lead     []Frame
	onset    time.Time
	until    time.Time
	lastLoud time.Time
	rest     bool
	late     bool
	named    bool
	silenced bool
	hushed   bool
	muting   bool
	why      string
	current  *take
	draining []*take
	ids      uint64
	turn     int
	turnAt   int
	loud     int
	noted    bool
	last     *answer
	answers  []*answer
	fresh    bool
	waiting  []waitingCaption

	presentation string
	followUntil  time.Time
	followCap    time.Time
	admitted     time.Time
	spent        time.Time
	spentCap     time.Time
	talked       bool
	stale        bool
	caller       string
	asker        string
	gen          int
	filled       bool
	passUntil    time.Time
	passed       bool
	passing      bool
	loudRun      int
	askedAt      time.Time
	cue          cueRecord
	cueHeld      bool
	cueDrop      bool
	cueReply     bool
	repeatDue    time.Time
	peopleRun    int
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
	v.silenced = false
	v.passUntil = time.Time{}
	v.clearFollowUp()
	switch mode {
	case SpeakOff:
		v.repeatDue = time.Time{}
		v.cueDrop, v.cueHeld = v.cueDrop || v.cueHeld, false
		v.discard(v.held)
		v.state, v.held, v.sure, v.lead, v.named = dropping, nil, 0, nil, false
	case SpeakFree:
		v.muteCueReply(now)
		if v.fresh || v.cueHeld || v.cueDrop {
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
	mode, silenced := v.mode, v.silenced
	v.cue, v.cueHeld, v.cueDrop, v.cueReply = cueRecord{}, false, false, false
	v.askedAt = time.Time{}
	v.set(SpeakOff, now)
	v.lastLoud, v.fresh = time.Time{}, true
	v.set(mode, now)
	v.silenced = silenced
}

func (v *voice) play(why string) {
	if v.passing && !v.passUntil.IsZero() {
		v.passed, v.passUntil = true, time.Time{}
	}
	v.passing, v.cueReply = false, false
	v.state, v.why, v.named, v.turnAt, v.admitted = playing, why, false, v.turn, time.Time{}
}

func (v *voice) drop() {
	v.state, v.named, v.turnAt, v.admitted = dropping, false, v.turn, time.Time{}
	v.truncate()
}

func (v *voice) truncate() {
	v.discard(v.held[v.sure:])
	v.held = v.held[:v.sure]
}

func (v *voice) discard(pieces []piece) {
	for _, p := range pieces {
		v.unqueue(p)
	}
}

func (v *voice) unqueue(p piece) {
	t := p.take
	if t == nil || !audible(&p.frame) {
		return
	}
	t.queued--
	if t.done && t.queued <= 0 {
		v.draining = slices.DeleteFunc(v.draining, func(o *take) bool { return o == t })
		v.report(t)
	}
}

func (v *voice) clearFollowUp() {
	v.followUntil, v.followCap, v.admitted = time.Time{}, time.Time{}, time.Time{}
	v.spent, v.spentCap, v.caller, v.asker = time.Time{}, time.Time{}, "", ""
	v.talked, v.stale = false, false
	v.gen++
}

func (v *voice) end(now time.Time) {
	open := v.followOpen(now) || v.presentation != ""
	continuing := v.rest
	v.turn++
	v.rest, v.named = false, false
	switch v.why {
	case whyFollowUpWindow, whyPresentation, whyQA:
	case whyFollowUp:
		if !open {
			return
		}
	default:
		return
	}
	if v.state == holding && !continuing {
		v.discard(v.held[:v.sure])
		v.held, v.sure = v.held[v.sure:], 0
		return
	}
	v.discard(v.held)
	v.state, v.held, v.sure = dropping, nil, 0
}

func (v *voice) busy(now time.Time) bool {
	return now.Sub(v.lastLoud) < restPause || v.state == holding || len(v.waiting) > 0 ||
		slices.ContainsFunc(v.held, func(p piece) bool { return audible(&p.frame) })
}

func (v *voice) followOpen(now time.Time) bool {
	return !v.followUntil.IsZero() && now.Before(v.followUntil)
}

func (v *voice) renew(t *take, now time.Time) {
	if t == nil || t.gen != v.gen || v.mode != SpeakCalled || v.fresh || v.presentation != "" || now.Before(v.admitted) {
		return
	}
	switch t.why {
	case whyCalled, whyFollowUpWindow:
	case whyFollowUp:
		if !v.followOpen(now) {
			return
		}
	default:
		return
	}
	until := now.Add(followUpWindow)
	if !v.followCap.IsZero() && until.After(v.followCap) {
		until = v.followCap
	}
	if until.After(now) {
		v.followUntil = until
	}
}

func (v *voice) presented() string {
	if v.presentation == qaPhase {
		return whyQA
	}
	return whyPresentation
}

func (v *voice) present(phase string) {
	if v.presentation == phase {
		return
	}
	v.presentation = phase
	v.silenced = false
	if phase == "" {
		v.turn++
		v.rest = false
		return
	}
	v.clearFollowUp()
	if v.mode == SpeakCalled {
		v.muteCueReply(time.Now())
	}
	if v.mode == SpeakCalled && v.state == holding && !v.cueHeld {
		v.play(v.presented())
	}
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
	v.stale = v.talked
	reply := v.cue.covers(now)
	rest := !reply && v.state == playing && v.turn == v.turnAt && pause < restLongest && !(v.why == whyRepeat && pause >= restPause)
	v.passing = false
	v.flush()
	v.onset, v.loud, v.noted = now, 0, false
	v.current = &take{onset: now, gen: v.gen}
	v.sure = len(v.held)
	for _, f := range v.lead {
		v.push(f)
	}
	v.lead = nil
	v.cue, v.repeatDue = cueRecord{}, time.Time{}
	v.cueDrop = v.cueDrop && pause < restPause
	uncalled := !v.fresh && !v.silenced && (v.mode == SpeakFree || v.mode == SpeakCalled && v.presentation != "")
	v.cueReply = reply && !uncalled || v.cueReply && pause < restPause
	v.muting = v.mode == SpeakCalled && (v.hushed && !(rest && pause < restPause) || v.muting && pause < restPause)
	switch {
	case v.mode == SpeakOff:
		v.drop()
	case v.cueDrop:
		v.state, v.turnAt = dropping, v.turn
		v.truncate()
	case reply && uncalled && !now.Before(v.passUntil):
		v.cueHeld = true
		v.state, v.rest, v.late, v.until = holding, false, true, now.Add(callWait)
	case v.mode == SpeakFree && !v.fresh && !v.silenced:
		v.play(whyFree)
	case v.muting:
		v.state, v.turnAt = dropping, v.turn
		v.truncate()
	case v.mode == SpeakCalled && v.presentation != "" && !v.fresh && !v.silenced:
		v.play(v.presented())
	case v.mode != SpeakOff && now.Before(v.passUntil) && pause >= restPause:
		v.passing = true
		v.state, v.rest, v.late, v.until = holding, false, true, now.Add(callWait)
	case v.named:
		v.play(whyCalled)
	case now.Before(v.admitted):
		v.play(whyFollowUpWindow)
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
		v.lastLoud, v.talked = now, false
		v.askedAt = time.Time{}
		v.loud++
		if v.current == nil {
			v.current = &take{onset: now, gen: v.gen}
		}
		v.current.end = now
		v.current.in++
		v.loudRun++
	} else {
		v.loudRun = 0
	}
	if v.passing && v.state == holding && v.loudRun >= loudFrames && !v.passUntil.IsZero() {
		v.play(whyRepeat)
	}
	if v.state == holding && !now.Before(v.until) {
		if v.rest {
			why := v.why
			if v.late && why != whyRepeat {
				why = whyFollowUp
			}
			v.play(why)
		} else {
			v.cueDrop, v.cueHeld = v.cueHeld, false
			v.drop()
		}
	}
	v.note(now)
	v.tally(now)
	if v.state == dropping && v.mode == SpeakFree && !v.fresh && !v.silenced && !v.cueDrop {
		if v.current != nil && audible(in) {
			v.current.out++
		}
		return *in
	}
	if v.state == dropping {
		v.lead = append(v.lead, *in)
		v.lead = v.lead[max(0, len(v.lead)-leadFrames):]
	} else {
		v.push(*in)
		if len(v.held)-v.sure > heldFrames {
			v.unqueue(v.held[v.sure])
			v.held = slices.Delete(v.held, v.sure, v.sure+1)
		}
	}
	for (v.state == playing || v.sure > 0) && len(v.held) > 0 {
		p := v.held[0]
		out = p.frame
		v.held = v.held[1:]
		v.sure = max(0, v.sure-1)
		if audible(&out) {
			v.quiet = 0
			if p.take != nil {
				p.take.out++
				v.renew(p.take, now)
				v.unqueue(p)
			}
			break
		}
		if v.quiet++; v.quiet <= calmFrames || len(v.held) == 0 {
			break
		}
	}
	return out
}

func (v *voice) push(f Frame) {
	if v.current != nil && audible(&f) {
		v.current.queued++
	}
	v.held = append(v.held, piece{f, v.current})
}

func (v *voice) tally(now time.Time) {
	t := v.current
	if t == nil {
		return
	}
	if !t.decided && v.state != holding {
		t.decided, t.heldFor = true, now.Sub(t.onset)
	}
	if now.Sub(v.lastLoud) >= restPause && v.state != holding {
		v.flush()
		return
	}
	switch {
	case v.state == playing:
		t.why = v.why
	case t.why != "":
	case v.mode == SpeakOff:
		t.why = whyOff
	case v.muting:
		t.why = whyNotice
	}
}

func (v *voice) flush() {
	t := v.current
	v.current = nil
	if t == nil {
		return
	}
	t.done = true
	if t.queued > 0 {
		v.draining = append(v.draining, t)
		return
	}
	v.report(t)
}

func (v *voice) finish() {
	v.flush()
	for _, t := range v.draining {
		v.report(t)
	}
	v.draining = nil
}

func (a *answer) delivery() (string, string) {
	if a == nil || a.disposition == "" || a.inFrames < loudFrames {
		return "", ""
	}
	reason := a.reason
	if reason == "" {
		reason = whyUncalled
	}
	switch {
	case a.outFrames == 0:
		return answerDropped, reason
	case a.inFrames-a.outFrames >= partlyFrames:
		return answerPartly, reason
	}
	return answerPlayed, reason
}

func (c *Caption) mark(a *answer) bool {
	delivery, reason := a.delivery()
	if delivery == "" || c.Delivery == delivery && c.DeliveryReason == reason {
		return false
	}
	c.Delivery, c.DeliveryReason, c.Unheard = delivery, reason, delivery == answerDropped
	return true
}

func disposition(in, out int) string {
	switch {
	case out == 0:
		return answerDropped
	case out < in:
		return answerPartly
	}
	return answerPlayed
}

func (v *voice) report(t *take) {
	if a := t.answer; a != nil {
		if a.onset.IsZero() || t.onset.Before(a.onset) {
			a.onset = t.onset
		}
		a.inFrames += t.in
		a.outFrames += t.out
		a.reason = t.why
		a.disposition = disposition(a.inFrames, a.outFrames)
		v.filled = true
	}
	if t.in < loudFrames {
		return
	}
	why := t.why
	played := slices.Contains([]string{whyCalled, whyFollowUp, whyFree, whyFollowUpWindow, whyPresentation, whyQA, whyRepeat}, why)
	if why == "" {
		why = whyUncalled
	}
	slog.Info("meeting: answer", "played", played, "reason", why, "duration_ms", (t.end.Sub(t.onset) + frameTime).Milliseconds(),
		"in_frames", t.in, "out_frames", t.out, "held_ms", t.heldFor.Milliseconds(), "disposition", disposition(t.in, t.out))
}

var bareAcks = []string{"嗯", "好的", "好", "對", "对", "是的", "是", "了解", "收到", "謝謝", "谢谢", "感謝", "感谢", "沒事", "没事", "沒問題", "没问题", "喔", "哦", "啊", "okay", "ok", "thankyou", "thanks", "gotit", "yes", "yeah", "yep", "sure", "alright", "uhhuh", "mm", "hmm"}

func isBareAck(text string) bool {
	rest := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, text)
	for rest != "" {
		i := slices.IndexFunc(bareAcks, func(a string) bool { return strings.HasPrefix(rest, a) })
		if i < 0 {
			return false
		}
		rest = rest[len(bareAcks[i]):]
	}
	return true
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
	return m.inWide(before) || m.inWide(string(said[skip:]))
}

func (v *voice) silence() {
	v.silenced = true
	v.named, v.rest, v.passing = false, false, false
	v.passUntil, v.askedAt = time.Time{}, time.Time{}
	v.clearFollowUp()
	v.discard(v.held)
	v.state, v.held, v.sure, v.lead = dropping, nil, 0, nil
	v.turnAt = v.turn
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
			v.ids++
			v.last = &answer{heard: heard, turn: v.turnAt, id: v.ids}
			v.answers = append(v.answers, v.last)
			v.answers = v.answers[max(0, len(v.answers)-keptAnswers):]
		}
	}
	if v.current != nil {
		v.current.answer = v.last
	}
	if v.lastLoud.Equal(now) {
		v.last.end = now
	}
}

func (v *voice) activeForBareQuiet(now time.Time) bool {
	playingNow := (v.state == playing || v.mode == SpeakFree && !v.fresh && !v.silenced) &&
		(!v.lastLoud.IsZero() && now.Sub(v.lastLoud) < restPause || slices.ContainsFunc(v.held, func(p piece) bool { return audible(&p.frame) }))
	return playingNow || v.state == holding && v.rest || v.followOpen(now) || now.Before(v.admitted)
}

func (v *voice) user(text, who string, known []string, now time.Time) bool {
	decision := v.name.judge(text, known)
	quiet := decision == matchQuiet || (decision == matchNone && v.activeForBareQuiet(now) && isBareQuietOrder(text))
	if !quiet && v.state == playing && v.why == whyCalled && now.Sub(v.onset) < lateCaption {
		return false
	}
	v.turn++
	if v.fresh {
		v.fresh = false
		if v.state == dropping {
			v.loud = notCounted
		}
	}
	if quiet {
		v.cue, v.cueDrop, v.cueHeld = cueRecord{}, v.cueDrop || v.cueHeld, false
		v.silence()
		return true
	}
	v.cue, v.cueHeld = cueRecord{}, false
	called := decision == matchCall
	if called {
		v.silenced = false
	}
	v.named = v.mode != SpeakOff && (v.named || called)
	if v.mode == SpeakCalled {
		v.follow(text, who, known, called, decision == matchMention, now)
	}
	if v.mode != SpeakOff && (called || now.Before(v.admitted) || !v.silenced && (v.mode == SpeakFree || v.presentation != "")) {
		v.askedAt = now
	}
	if v.state != holding {
		return false
	}
	if v.mode == SpeakFree && !v.silenced {
		v.play(whyFree)
		return false
	}
	if v.presentation != "" && !v.silenced {
		v.play(v.presented())
		return false
	}
	if v.named {
		v.play(whyCalled)
		return false
	}
	if now.Before(v.admitted) {
		if v.stale {
			v.state, v.turnAt = dropping, v.turn
			v.truncate()
			return false
		}
		v.play(whyFollowUpWindow)
		return false
	}
	v.rest = false
	if until := v.onset.Add(callWait); v.until.Before(until) {
		v.until = until
	}
	return false
}

type cueRecord struct {
	open, cut bool
	until     time.Time
}

func (c cueRecord) covers(now time.Time) bool {
	return c.open && (c.until.IsZero() || now.Before(c.until))
}

func (v *voice) cueStarted() { v.cue = cueRecord{open: true} }

func (v *voice) cueSent(now time.Time) {
	if v.cue.open {
		v.cue.until = now.Add(answerStale)
	}
}

func (v *voice) cueInterrupted(now time.Time) {
	v.cueSent(now)
	v.cue.cut = true
}

func (v *voice) muteCueReply(now time.Time) {
	if !v.cueReply || v.state != holding && now.Sub(v.lastLoud) >= restPause {
		return
	}
	v.cueReply = false
	if v.state == holding {
		v.cueHeld, v.rest = true, false
	} else {
		v.cueDrop = true
	}
}

func (v *voice) cueDropped() { v.cue = cueRecord{} }

func (v *voice) peopleSpoke() {
	if !v.cue.cut {
		v.cue = cueRecord{}
	}
}

func (v *voice) claude(c Caption, now time.Time) {
	v.waiting = append(v.waiting, waitingCaption{c, now.Add(matchWait)})
}

func (v *voice) judged(now time.Time, all bool) []judged {
	var out []judged
	for len(v.waiting) > 0 {
		c := v.waiting[0]
		if !all && (v.state == holding || len(v.answers) == 0 && now.Before(c.until)) {
			break
		}
		for len(v.answers) > 1 && now.Sub(v.answers[0].end) > answerStale {
			v.answers = v.answers[1:]
		}
		heard := v.mode != SpeakOff
		var record *answer
		if len(v.answers) > 0 {
			record = v.answers[0]
			heard = record.heard
			v.answers = v.answers[1:]
		} else if v.last != nil {
			heard = v.last.heard
			if c.until.Add(-matchWait).Sub(v.last.end) < restPause {
				record = v.last
			}
		}
		c.Unheard = !heard
		c.mark(record)
		out = append(out, judged{c.Caption, record})
		v.waiting = v.waiting[1:]
	}
	return out
}
