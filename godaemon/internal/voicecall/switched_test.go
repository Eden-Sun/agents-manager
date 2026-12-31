package voicecall

import (
	"bytes"
	"context"
	"testing"
	"time"
)

type gatedSpeaker struct {
	Device
	reading chan struct{}
	give    chan []byte
}

func (g *gatedSpeaker) ReadSpeaker(frame []byte) error {
	g.reading <- struct{}{}
	copy(frame, <-g.give)
	return nil
}

func pumped(t *testing.T, before func(*Call)) (*Call, *gatedSpeaker) {
	t.Helper()
	c := cueCall(&cueTalk{})
	c.speaker = newRing()
	if before != nil {
		before(c)
	}
	dev := &gatedSpeaker{reading: make(chan struct{}), give: make(chan []byte)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.pumpSpeaker(ctx, dev)
	}()
	<-dev.reading
	t.Cleanup(func() {
		cancel()
		dev.give <- nil
		<-done
	})
	return c, dev
}

func (g *gatedSpeaker) deliver(frame []byte) {
	g.give <- frame
	<-g.reading
}

func locked(f func(*Call)) func(*Call) {
	return func(c *Call) {
		c.mu.Lock()
		defer c.mu.Unlock()
		f(c)
	}
}

var (
	holdStarts = locked(func(c *Call) { c.startHoldLocked(time.Now()) })
	holdEnds   = locked((*Call).releaseHoldLocked)
	reopens    = locked((*Call).reopenLocked)
	attaches   = locked(func(c *Call) { c.attachLocked(time.Now()) })
)

func TestASpeakerFrameFromBeforeASwitchIsDroppedAndTheNextOneIsNot(t *testing.T) {
	loud, silent := pcm(200, 1), make([]byte, len(pcm(200, 1)))
	redialOn := func(c *Call) { c.setRedialling(true, NoticeRedial) }
	redialOff := func(c *Call) { c.setRedialling(false, NoticeRedialed) }
	for name, x := range map[string]struct {
		before, between func(*Call)
		next            []byte
	}{
		"a redial begins":       {nil, redialOn, silent},
		"a redial ends":         {redialOn, redialOff, loud},
		"a hold begins":         {nil, holdStarts, nil},
		"a hold ends":           {holdStarts, holdEnds, loud},
		"a hold is reopened":    {holdStarts, reopens, loud},
		"a link attaches again": {nil, attaches, loud},
	} {
		t.Run(name, func(t *testing.T) {
			c, dev := pumped(t, x.before)
			x.between(c)
			dev.deliver(loud)
			if f, ok := c.speaker.pop(); ok {
				t.Fatal("the old frame got through with peak", framePeak(f))
			}
			dev.deliver(loud)
			f, ok := c.speaker.pop()
			if ok != (x.next != nil) || (ok && !bytes.Equal(f[:len(x.next)], x.next)) {
				t.Fatal("the frame read after the switch", ok, framePeak(f))
			}
		})
	}
}

func TestADroppedFrameDoesNotStopTheOpeningLine(t *testing.T) {
	c, dev := pumped(t, func(c *Call) {
		c.line.frames, c.line.started, c.line.next = sentence(3), true, 1
		c.timing.listenedAt = time.Now()
	})
	attaches(c)
	dev.deliver(pcm(200, 1))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timing.botHeard || c.timing.botLogged || c.line.over {
		t.Fatal("a dropped frame counted", c.timing.botHeard, c.timing.botLogged, c.line.over)
	}
}
