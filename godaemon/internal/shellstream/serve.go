package shellstream

import (
	"context"
	"io"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

type inbound struct {
	text string
}

func readLoop(ctx context.Context, conn *websocket.Conn, out chan<- inbound) {
	defer close(out)
	for {
		kind, r, err := conn.Reader(ctx)
		if err != nil {
			return
		}
		data, err := io.ReadAll(r)
		if err != nil {
			return
		}
		if kind != websocket.MessageText {
			continue
		}
		if !utf8.Valid(data) {
			return
		}
		select {
		case out <- inbound{text: string(data)}:
		case <-ctx.Done():
			return
		}
	}
}

func firstSize(ctx context.Context, in <-chan inbound) (uint32, uint32, bool) {
	t := time.NewTimer(sizeWait)
	defer t.Stop()
	for {
		select {
		case m, ok := <-in:
			if !ok {
				return 0, 0, false
			}
			if c, r, ok := ParseSize(m.text); ok {
				return c, r, true
			}
		case <-t.C:
			return 0, 0, false
		case <-ctx.Done():
			return 0, 0, false
		}
	}
}

func (h *Hub) Serve(ctx context.Context, conn *websocket.Conn, host, paneID string, sendTimeout time.Duration) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	in := make(chan inbound)
	go func() {
		defer gosafe.Recover("shellstream.Hub.Serve")
		readLoop(ctx, conn, in)
	}()
	send := func(msg []byte) bool {
		if ctx.Err() != nil {
			return false
		}
		timed, cancel := context.WithTimeout(ctx, sendTimeout)
		defer cancel()
		return conn.Write(timed, websocket.MessageText, msg) == nil
	}
	sendFrames := func(frames []*Frame, sent *uint64) bool {
		for _, f := range frames {
			if f.Seq <= *sent {
				continue
			}
			if !send(f.Message()) {
				return false
			}
			*sent = f.Seq
		}
		return true
	}
	cols, rows, ok := firstSize(ctx, in)
	if !ok {
		cols, rows = DefaultCols, DefaultRows
	}
	k := Key{Host: host, PaneID: paneID, Cols: cols, Rows: rows}
	j := h.attach(k)
	s := j.sub
	defer func() { s.leave() }()
	var sent uint64
	if !sendFrames(j.replay, &sent) {
		return
	}
	for {
		ev, status, ready := s.poll()
		if ready {
			switch status {
			case recvEvent:
				if ev.frame == nil {
					send(ErrorMessage(ev.code))
					return
				}
				if ev.frame.Seq <= sent {
					continue
				}
				sent = ev.frame.Seq
				if !send(ev.frame.Message()) {
					return
				}
			case recvLagged:
				var resent uint64
				if !sendFrames(h.replayOf(s.owner), &resent) {
					return
				}
				sent = max(sent, resent)
			case recvClosed:
				return
			}
			continue
		}
		select {
		case <-s.signal:
		case m, ok := <-in:
			if !ok {
				return
			}
			c, r, ok := ParseSize(m.text)
			if !ok || (c == cols && r == rows) {
				continue
			}
			oldSub := s
			k, cols, rows = Key{Host: host, PaneID: paneID, Cols: c, Rows: r}, c, r
			j := h.attach(k)
			s = j.sub
			oldSub.leave()
			sent = 0
			if !sendFrames(j.replay, &sent) {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}
