package shellstream

import (
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

type outcome int

const (
	outcomeStop outcome = iota
	outcomeRestart
	outcomeFallback
)

func (h *Hub) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-h.o.Background.Done():
		return false
	}
}

func (h *Hub) run(k Key, wake chan struct{}) {
	if !h.cooling(k.Host) {
		backoff := restartMin
	observe:
		for {
			out, lived := h.observeOnce(k, wake)
			switch out {
			case outcomeStop:
				return
			case outcomeRestart:
				if lived >= longLived {
					backoff = restartMin
				} else {
					backoff = min(backoff*2, restartMax)
				}
				if !h.sleep(backoff) {
					h.shutdown(k)
					return
				}
				if !h.keepAlive(k) {
					return
				}
			case outcomeFallback:
				h.o.Warn("herdr terminal session observe 不可用，這顆 host 改用快照輪詢一段時間", "host", k.Host, "pane", k.PaneID)
				h.startCooldown(k.Host)
				break observe
			}
		}
	}
	h.snapshot(k, wake)
}

func (h *Hub) observeOnce(k Key, wake chan struct{}) (outcome, time.Duration) {
	ctx := h.o.Background
	cmd, err := h.o.Source.ObserveCmd(ctx, k.Host, k.PaneID, k.Cols, k.Rows)
	if err != nil {
		h.fail(k, ErrorCode(err))
		return outcomeStop, 0
	}
	stream, err := h.o.StartObserve(cmd)
	if err != nil {
		h.o.Warn("起不來 herdr observe 子行程", "error", err)
		return outcomeFallback, 0
	}
	msgs := make(chan herdr.ObserveMsg)
	done := make(chan struct{})
	defer func() {
		close(done)
		stream.Close()
	}()
	go func() {
		defer close(msgs)
		for {
			m, ok := stream.Next()
			if !ok {
				return
			}
			select {
			case msgs <- m:
			case <-done:
				return
			}
		}
	}()
	started := h.o.Now()
	lived := func() time.Duration { return h.o.Now().Sub(started) }
	got := false
	ticker := time.NewTicker(geometryEvery)
	defer ticker.Stop()
	for {
		select {
		case m, ok := <-msgs:
			f, isFrame := m.(herdr.ObserveFrame)
			if !ok || !isFrame {
				if got {
					return outcomeRestart, lived()
				}
				return outcomeFallback, 0
			}
			got = true
			if h.publish(k, Raw{Full: f.Full, Cols: f.Width, Rows: f.Height, Bytes: f.Bytes}) {
				return outcomeRestart, lived()
			}
			if !h.keepAlive(k) {
				return outcomeStop, 0
			}
		case <-wake:
			if !h.keepAlive(k) {
				return outcomeStop, 0
			}
		case <-ticker.C:
			if !h.keepAlive(k) {
				return outcomeStop, 0
			}
			if _, _, err := h.o.Source.GeometryChecked(ctx, k.Host, k.PaneID); err != nil {
				h.fail(k, ErrorCode(err))
				return outcomeStop, 0
			}
		case <-ctx.Done():
			h.shutdown(k)
			return outcomeStop, 0
		}
	}
}

func (h *Hub) snapshot(k Key, wake chan struct{}) {
	ctx := h.o.Background
	var cadence Cadence
	var lastText, lastFP *uint64
	var cols, rows *uint32
	var checked *time.Time
	for {
		text, err := h.o.Source.ReadQuick(ctx, k.Host, k.PaneID, streamLines)
		if err != nil {
			h.fail(k, ErrorCode(err))
			return
		}
		textFP := Fingerprint(text, nil, nil)
		textChanged := lastText == nil || *lastText != textFP
		if textChanged || checked == nil || h.o.Now().Sub(*checked) >= geometryEvery {
			c, r, err := h.o.Source.GeometryChecked(ctx, k.Host, k.PaneID)
			if err != nil {
				h.fail(k, ErrorCode(err))
				return
			}
			cols, rows = c, r
			now := h.o.Now()
			checked = &now
		}
		fp := Fingerprint(text, cols, rows)
		changed := lastFP == nil || *lastFP != fp
		if changed {
			lastFP, lastText = &fp, &textFP
			h.publish(k, Snapshot{Text: text, Cols: cols, Rows: rows})
		}
		cadence.Observe(changed)
		if !h.keepAlive(k) {
			return
		}
		t := time.NewTimer(cadence.Delay())
		woke := false
		select {
		case <-t.C:
		case <-wake:
			woke = true
		case <-ctx.Done():
			t.Stop()
			h.shutdown(k)
			return
		}
		t.Stop()
		if woke {
			cadence.Reset()
			if !h.sleep(Fast) {
				h.shutdown(k)
				return
			}
		}
	}
}
