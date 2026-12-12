package shellstream

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

type outcome int

const (
	outcomeStop outcome = iota
	outcomeRestart
	outcomeFallback
)

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (h *Hub) run(e *entry) {
	k := e.key
	if !h.cooling(k.Host) {
		backoff := restartMin
	observe:
		for {
			out, lived := h.observeOnce(e)
			switch out {
			case outcomeStop:
				return
			case outcomeRestart:
				if lived >= longLived {
					backoff = restartMin
				} else {
					backoff = min(backoff*2, restartMax)
				}
				if !h.o.Sleep(e.ctx, backoff) {
					h.shutdown(e)
					return
				}
				if !h.keepAlive(e) {
					return
				}
			case outcomeFallback:
				h.o.Warn("herdr terminal session observe 不可用，這顆 host 改用快照輪詢一段時間", "host", k.Host, "pane", k.PaneID)
				h.startCooldown(k.Host)
				break observe
			}
		}
	}
	h.snapshot(e)
}

func (h *Hub) observeOnce(e *entry) (outcome, time.Duration) {
	k, ctx := e.key, e.ctx
	cmd, err := h.o.Source.ObserveCmd(ctx, k.Host, k.PaneID, k.Cols, k.Rows)
	if err != nil {
		h.failOrStop(e, err)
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
		for range msgs {
		}
	}()
	go func() {
		defer gosafe.Recover("shellstream.Hub.observeOnce")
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
			if h.publish(e, Raw{Full: f.Full, Cols: f.Width, Rows: f.Height, Bytes: f.Bytes}) {
				return outcomeRestart, lived()
			}
			if !h.keepAlive(e) {
				return outcomeStop, 0
			}
		case <-e.wake:
			if !h.keepAlive(e) {
				return outcomeStop, 0
			}
		case <-ticker.C:
			if !h.keepAlive(e) {
				return outcomeStop, 0
			}
			if _, _, err := h.o.Source.GeometryChecked(ctx, k.Host, k.PaneID); err != nil {
				h.failOrStop(e, err)
				return outcomeStop, 0
			}
		case <-ctx.Done():
			h.shutdown(e)
			return outcomeStop, 0
		}
	}
}

func (h *Hub) snapshot(e *entry) {
	k, ctx := e.key, e.ctx
	var cadence Cadence
	var lastText, lastFP *uint64
	var cols, rows *uint32
	var checked *time.Time
	for {
		text, err := h.o.Source.ReadQuick(ctx, k.Host, k.PaneID, streamLines)
		if err != nil {
			h.failOrStop(e, err)
			return
		}
		textFP := Fingerprint(text, nil, nil)
		textChanged := lastText == nil || *lastText != textFP
		if textChanged || checked == nil || h.o.Now().Sub(*checked) >= geometryEvery {
			c, r, err := h.o.Source.GeometryChecked(ctx, k.Host, k.PaneID)
			if err != nil {
				h.failOrStop(e, err)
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
			h.publish(e, Snapshot{Text: text, Cols: cols, Rows: rows})
		}
		cadence.Observe(changed)
		if !h.keepAlive(e) {
			return
		}
		t := time.NewTimer(cadence.Delay())
		woke := false
		select {
		case <-t.C:
		case <-e.wake:
			woke = true
		case <-ctx.Done():
			t.Stop()
			h.shutdown(e)
			return
		}
		t.Stop()
		if woke {
			cadence.Reset()
			if !h.o.Sleep(ctx, Fast) {
				h.shutdown(e)
				return
			}
		}
	}
}
