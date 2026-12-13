package portal

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

type Event struct {
	Name    string
	Data    string
	Comment bool
}

func (e Event) Wire() []byte {
	if e.Comment {
		return []byte(":\n\n")
	}
	var b strings.Builder
	b.WriteString("event: ")
	b.WriteString(e.Name)
	b.WriteString("\n")
	for _, l := range strings.Split(e.Data, "\n") {
		b.WriteString("data: ")
		b.WriteString(l)
		b.WriteString("\n")
	}
	b.WriteString("\n")
	return []byte(b.String())
}

type stream struct {
	p         *Portal
	token     string
	botID     string
	rx        *eventbus.Receiver[eventbus.WsEvent]
	kicks     *kickSub
	slot      *Permit
	shareSlot *PerSharePermit
	pending   bool
	revoked   bool
	recheckAt time.Time
}

func (p *Portal) newStream(token, botID string, slot *Permit, shareSlot *PerSharePermit, pending bool) *stream {
	return &stream{
		p:         p,
		token:     token,
		botID:     botID,
		rx:        p.d.Bus.Subscribe(),
		kicks:     subscribeKicks(),
		slot:      slot,
		shareSlot: shareSlot,
		pending:   pending,
		recheckAt: time.Now().Add(p.recheck),
	}
}

func (s *stream) Close() {
	s.rx.Close()
	s.kicks.close()
	s.slot.Release()
	s.shareSlot.Release()
}

func (s *stream) stillValid(ctx context.Context) bool {
	g, f := s.p.authorityLock(ctx, s.token, s.botID)
	if f != authOK {
		return false
	}
	g.Unlock()
	return true
}

func (p *Portal) status(ctx context.Context, botID string) string {
	status, err := p.d.Env.ShareStatus(ctx, botID)
	if err != nil {
		return "unknown"
	}
	return status
}

func statusEvent(status string) Event {
	b, _ := serdejson.MarshalSorted(map[string]any{"status": status})
	return Event{Name: "status", Data: string(b)}
}

func (s *stream) Next(ctx context.Context, keepAlive <-chan time.Time) (Event, bool) {
	if s.pending {
		s.pending = false
		g, f := s.p.authorityLock(ctx, s.token, s.botID)
		if f != authOK {
			return Event{}, false
		}
		defer g.Unlock()
		return statusEvent(s.p.status(ctx, s.botID)), true
	}
	for {
		ev, wake, err := s.rx.Poll()
		var lagged *eventbus.LaggedError
		switch {
		case err == nil:
			if out, ok := s.mapEvent(ctx, ev); ok {
				return out, true
			}
			if s.revoked {
				return Event{}, false
			}
			continue
		case errors.As(err, &lagged):
			if !s.stillValid(ctx) {
				return Event{}, false
			}
			return Event{Name: "resync", Data: "{}"}, true
		case !errors.Is(err, eventbus.ErrEmpty):
			return Event{}, false
		}
		timer := time.NewTimer(time.Until(s.recheckAt))
		select {
		case <-ctx.Done():
			timer.Stop()
			return Event{}, false
		case <-wake:
			timer.Stop()
		case id := <-s.kicks.ch:
			timer.Stop()
			if (id == s.botID || s.kicks.takeLagged()) && !s.stillValid(ctx) {
				return Event{}, false
			}
		case <-timer.C:
			if !s.stillValid(ctx) {
				return Event{}, false
			}
			s.recheckAt = time.Now().Add(s.p.recheck)
		case <-keepAlive:
			timer.Stop()
			return Event{Comment: true}, true
		}
	}
}

func (s *stream) mapEvent(ctx context.Context, ev eventbus.WsEvent) (Event, bool) {
	v, err := serdejson.DecodeAny(string(ev.Data()))
	if err != nil {
		return Event{}, false
	}
	data, _ := v.(map[string]any)
	if id, _ := data["bot_id"].(string); data == nil || id != s.botID {
		return Event{}, false
	}
	g, f := s.p.authorityLock(ctx, s.token, s.botID)
	if f != authOK {
		s.revoked = true
		return Event{}, false
	}
	defer g.Unlock()
	switch ev.Kind {
	case eventbus.KindMessageAdded:
		m, ok := data["message"].(map[string]any)
		if !ok {
			return Event{}, false
		}
		str := func(k string) *string {
			if v, ok := m[k].(string); ok {
				return &v
			}
			return nil
		}
		role := str("role")
		if role == nil {
			return Event{}, false
		}
		shown := false
		switch *role {
		case "user":
			shown = ShownToShare(*role, str("relay_from"), str("rewound_at"))
		case "assistant":
			if id := str("id"); id != nil {
				shown = s.visible(ctx, *id)
			}
		}
		id := str("id")
		if !shown || id == nil {
			return Event{}, false
		}
		content, at := "", ""
		if c := str("content"); c != nil {
			content = *c
		}
		if c := str("created_at"); c != nil {
			at = *c
		}
		b, err := serdejson.MarshalSorted(PublicMessage(*id, *role, content, str("attachments_json"), str("relay_from"), at))
		if err != nil {
			return Event{}, false
		}
		return Event{Name: "message", Data: string(b)}, true
	case eventbus.KindMessagesRewound:
		return Event{Name: "resync", Data: "{}"}, true
	case eventbus.KindBotStatus:
		return statusEvent(s.p.status(ctx, s.botID)), true
	}
	return Event{}, false
}

func (s *stream) visible(ctx context.Context, id string) bool {
	var shown bool
	err := s.p.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, strings.Replace(sqlVisibleTpl, "{VISIBLE_SQL}", VisibleSQL, 1), id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&shown)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return err == nil && shown
}

func (p *Portal) events(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	botID, g, ok := p.authorizedBot(w, r, token)
	if !ok {
		return
	}
	shareSlot, ok := p.shareStreams.TryAcquire(botID)
	if !ok {
		g.Unlock()
		tooMany(w, 10, "streams_per_share")
		return
	}
	slot, ok := p.streams.TryAcquire()
	if !ok {
		shareSlot.Release()
		g.Unlock()
		w.Header().Set("Retry-After", "10")
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "too_many_streams"})
		return
	}
	if wait, limited := p.limits.Take(botID, "stream", StreamsPerMin, time.Minute); limited {
		slot.Release()
		shareSlot.Release()
		g.Unlock()
		tooMany(w, wait, "stream")
		return
	}
	g.Unlock()
	if _, err := p.d.Env.ShareStatus(r.Context(), botID); errors.Is(err, admin.ErrNotWired) {
		slot.Release()
		shareSlot.Release()
		notWired(w, "bot links")
		return
	}
	if p.d.Bus == nil {
		slot.Release()
		shareSlot.Release()
		unavailable(w)
		return
	}
	s := p.newStream(token, botID, slot, shareSlot, true)
	defer s.Close()
	flusher, ok := w.(http.Flusher)
	if !ok {
		unavailable(w)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		defer gosafe.Recover("share portal events shutdown")
		select {
		case <-p.d.Shutdown:
			cancel()
		case <-ctx.Done():
		}
	}()
	ka := time.NewTimer(p.keepAlive)
	defer ka.Stop()
	for {
		ev, ok := s.Next(ctx, ka.C)
		if !ok {
			return
		}
		if _, err := w.Write(ev.Wire()); err != nil {
			return
		}
		flusher.Flush()
		if !ka.Stop() {
			select {
			case <-ka.C:
			default:
			}
		}
		ka.Reset(p.keepAlive)
	}
}
