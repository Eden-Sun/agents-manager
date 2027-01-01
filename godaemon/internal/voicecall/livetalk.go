package voicecall

import (
	"maps"
	"time"
)

type Caption struct {
	Type   string `json:"type"`
	CallID string `json:"call_id"`
	Seq    uint64 `json:"seq"`
	Who    string `json:"who"`
	Text   string `json:"text"`
	After  string `json:"after"`
	At     string `json:"at"`
}

type liveTalk struct {
	heard heardTalk
	told  map[*heardLine]Caption
	seq   uint64
	read  time.Time
}

func (t *liveTalk) next(screen string, at time.Time, hide func(*heardLine, talkRow) bool, tell func(Caption) bool) {
	from := t.read
	if from.IsZero() {
		from = at
	}
	t.read = at
	t.heard.next(readTalk(screen))
	live := map[*heardLine]bool{}
	for _, line := range t.heard.known {
		live[line] = true
	}
	for _, row := range t.heard.shown {
		live[row.line] = true
	}
	maps.DeleteFunc(t.told, func(line *heardLine, _ Caption) bool { return !live[line] })
	if t.told == nil {
		t.told = map[*heardLine]Caption{}
	}
	for i, row := range t.heard.shown {
		if row.line == nil {
			continue
		}
		said, known := t.told[row.line]
		if known && (said.Seq == 0 || said.Text == row.Text) {
			continue
		}
		if i < t.heard.first {
			t.told[row.line] = Caption{}
			continue
		}
		if !known {
			if hide(row.line, row) {
				continue
			}
			said = Caption{Type: "said", Seq: t.seq + 1, Who: row.Who, After: holdStamp(from), At: holdStamp(at)}
		}
		said.Text = row.Text
		if !tell(said) {
			return
		}
		t.seq = max(t.seq, said.Seq)
		t.told[row.line] = said
	}
}

func (t *liveTalk) skip(screen string, at time.Time) {
	t.next(screen, at, func(*heardLine, talkRow) bool { return false }, func(Caption) bool { return false })
	t.told = map[*heardLine]Caption{}
	for _, line := range t.heard.known {
		t.told[line] = Caption{}
	}
	for _, row := range t.heard.shown {
		if row.line != nil {
			t.told[row.line] = Caption{}
		}
	}
}

func (c *Call) caption(screen string, at time.Time) {
	if c.meeting != nil || screen == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held || c.link == nil || c.over || c.hungUp.Load() {
		return
	}
	hide := func(line *heardLine, row talkRow) bool { return c.rule.hides(line, row.Who, row.Text, at) }
	c.talk.next(screen, at, hide, func(said Caption) bool {
		if c.link == nil || len(c.link.Events) >= cap(c.link.Events)/2 {
			return false
		}
		said.CallID = c.ID
		c.rule.captioned(&said, at)
		c.sendLocked(said)
		return true
	})
}
