package voicecall

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

type macDevice struct {
	m      *Mac
	w      *macWire
	rec    *macRecord
	tunnel MacTunnel
	in     *ring
	done   chan struct{}
	stuck  chan struct{}

	mu        sync.Mutex
	shut      bool
	stopping  bool
	fault     string
	bye       bool
	recording bool
	closed    bool
	isStuck   bool
	input     string
}

var byeReasons = map[string]string{
	"input_changed": EndMacInput,
	"device_lost":   EndMacDevice,
	"claude_gone":   EndBotStopped,
}

func (d *macDevice) read() {
	for {
		audio, msg, err := d.w.read(d.m.Timing.Silence)
		if err != nil {
			d.end(EndMacLink, false)
			return
		}
		if audio != nil {
			d.in.push(audio)
			continue
		}
		switch msg.Type {
		case "state":
			d.state(msg)
		case "bye":
			reason := byeReasons[msg.Reason]
			if reason == "" {
				reason = EndAudioFailed
			}
			if msg.Input == InputOther || msg.Input == InputNone {
				d.mu.Lock()
				d.input = msg.Input
				d.mu.Unlock()
			}
			d.end(reason, true)
			return
		}
	}
}

func (d *macDevice) state(msg macMessage) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.recording = msg.Recording
	if msg.Stuck && d.stopping && !d.isStuck {
		d.isStuck = true
		close(d.stuck)
	}
}

func (d *macDevice) end(reason string, bye bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.shut {
		return
	}
	d.shut, d.fault, d.bye = true, reason, bye
	close(d.done)
}

func (d *macDevice) settle(wait time.Duration) {
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-d.done:
	case <-d.stuck:
	case <-t.C:
	}
}

func (d *macDevice) WriteMic(frame []byte) error {
	select {
	case <-d.done:
		return errMacClosed
	default:
	}
	if err := d.w.send(macAudio, frame); err != nil {
		d.settle(macWriteWait)
		d.end(EndMacLink, false)
		return errMacClosed
	}
	return nil
}

func (d *macDevice) WriteMicProven(frame []byte) (bool, error) {
	if err := d.WriteMic(frame); err != nil {
		return false, err
	}
	return d.InUse(context.Background())
}

func (d *macDevice) ReadSpeaker(frame []byte) error {
	for {
		if got, ok := d.in.pop(); ok {
			copy(frame, got)
			return nil
		}
		select {
		case <-d.done:
			return errMacClosed
		case <-d.in.ready:
		}
	}
}

func (d *macDevice) InUse(context.Context) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.recording, nil
}

func (d *macDevice) Done() <-chan struct{} { return d.done }

func (d *macDevice) Fault() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fault
}

func (d *macDevice) Stuck() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.isStuck
}

func (d *macDevice) Input() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.input
}

func (d *macDevice) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed, d.stopping = true, true
	d.mu.Unlock()
	_ = d.w.control(macStop{Type: "stop"})
	d.settle(d.m.Timing.Bye)
	d.mu.Lock()
	clean := d.bye
	d.mu.Unlock()
	d.end(EndMacLink, false)
	_ = d.w.conn.Close()
	d.tunnel.Close()
	if !clean {
		slog.Warn("voice call: the Mac helper did not confirm the end; it is checked again in the background", "host", d.rec.Host, "bot", d.rec.Owner.BotID)
	}
	d.m.finish(d.rec, clean)
}
