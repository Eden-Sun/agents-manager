package voicecall

import "time"

const (
	replySilence = 600 * time.Millisecond
	replyStart   = 4 * time.Second
	replyLimit   = 7 * time.Second

	dropNone    = "none"
	dropOpen    = "open"
	dropSilence = "silence"
	dropLimit   = "limit"
	dropUser    = "user"
	dropStopped = "stopped"
	dropUnclear = "unclear"
)

type replyDrop struct {
	from    time.Time
	last    time.Time
	dropped int
	quiet   int
	why     string
}

func (d *replyDrop) arm(now time.Time, clear bool) {
	if d.why != "" {
		return
	}
	d.from, d.why = now, dropOpen
	if !clear {
		d.why = dropUnclear
	}
}

func (d *replyDrop) settle(now time.Time) {
	if d.why != dropOpen {
		return
	}
	limit := d.from.Add(replyStart)
	if !d.last.IsZero() {
		limit = d.from.Add(replyLimit)
		if silent := d.last.Add(replySilence); silent.Before(limit) && !now.Before(silent) {
			d.why = dropSilence
			return
		}
	}
	if !now.Before(limit) {
		d.why = dropLimit
	}
}

func (d *replyDrop) end(why string, now time.Time) {
	d.settle(now)
	if d.why == dropOpen {
		d.why = why
	}
}

func (d *replyDrop) take(audible bool, now time.Time) bool {
	d.settle(now)
	if d.why != dropOpen {
		return false
	}
	if audible {
		d.last = now
		d.dropped += d.quiet + 1
		d.quiet = 0
	} else if !d.last.IsZero() {
		d.quiet++
	}
	return true
}

func (d *replyDrop) report(now time.Time) (int64, string) {
	d.settle(now)
	if d.why == "" {
		return 0, dropNone
	}
	return (time.Duration(d.dropped) * frameTime).Milliseconds(), d.why
}
