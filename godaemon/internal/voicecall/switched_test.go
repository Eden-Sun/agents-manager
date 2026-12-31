package voicecall

import (
	"bytes"
	"testing"
	"time"
)

func TestSoundReadBeforeARedialIsNotHeardAfterIt(t *testing.T) {
	c := cueCall(&cueTalk{})
	c.speaker = newRing()
	frame := pcm(200, 1)
	c.setRedialling(true, NoticeRedial)
	c.botSound(frame)
	if f, ok := c.speaker.pop(); !ok || !bytes.Equal(f, make([]byte, len(f))) {
		t.Fatal("wanted silence", ok, framePeak(f))
	}
}

func TestSoundReadBeforeAHoldIsDropped(t *testing.T) {
	c := cueCall(&cueTalk{})
	c.speaker = newRing()
	frame := pcm(200, 1)
	c.mu.Lock()
	c.startHoldLocked(time.Now())
	c.mu.Unlock()
	c.botSound(frame)
	if _, ok := c.speaker.pop(); ok {
		t.Fatal("a held call got sound")
	}
}
