package voicecall

import "time"

const (
	replySilence = 600 * time.Millisecond
	replyLimit   = 4 * time.Second

	dropNone    = "none"
	dropOpen    = "open"
	dropSilence = "silence"
	dropLimit   = "limit"
	dropUser    = "user"
)

type replyDrop struct {
	until   time.Time
	last    time.Time
	dropped int
	quiet   int
	why     string
}

func (d *replyDrop) arm(now time.Time) {
	if d.why == "" {
		d.until, d.why = now.Add(replyLimit), dropOpen
	}
}

func (d *replyDrop) settle(now time.Time) {
	if d.why != dropOpen {
		return
	}
	if silent := d.last.Add(replySilence); !d.last.IsZero() && silent.Before(d.until) && !now.Before(silent) {
		d.why = dropSilence
	} else if !now.Before(d.until) {
		d.why = dropLimit
	}
}

func (d *replyDrop) user(now time.Time) {
	d.settle(now)
	if d.why == dropOpen {
		d.why = dropUser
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
