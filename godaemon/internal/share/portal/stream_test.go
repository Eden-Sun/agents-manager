package portal

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type sse struct {
	resp *http.Response
	rd   *bufio.Reader
	stop context.CancelFunc
}

func (e *env) openSSE(token string) (*sse, int) {
	e.t.Helper()
	ctx, cancel := context.WithCancel(bg)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.srv.URL+"/s/"+token+"/api/events", nil)
	r, err := client().Do(req)
	if err != nil {
		cancel()
		e.t.Fatal(err)
	}
	if r.StatusCode != 200 {
		r.Body.Close()
		cancel()
		return nil, r.StatusCode
	}
	s := &sse{resp: r, rd: bufio.NewReader(r.Body), stop: cancel}
	e.t.Cleanup(s.close)
	return s, 200
}

func (s *sse) close() {
	s.stop()
	s.resp.Body.Close()
}

type sseRead int

const (
	sseEvent sseRead = iota
	sseEOF
	sseTimeout
)

func (s *sse) read(within time.Duration) (string, string, sseRead) {
	type ev struct{ name, data string }
	ch := make(chan *ev, 1)
	go func() {
		var name, data string
		for {
			line, err := s.rd.ReadString('\n')
			if err != nil {
				ch <- nil
				return
			}
			line = strings.TrimSuffix(line, "\n")
			switch {
			case line == "":
				if name != "" {
					ch <- &ev{name, data}
					return
				}
			case strings.HasPrefix(line, "event: "):
				name = line[7:]
			case strings.HasPrefix(line, "data: "):
				data = line[6:]
			}
		}
	}()
	select {
	case v := <-ch:
		if v == nil {
			return "", "", sseEOF
		}
		return v.name, v.data, sseEvent
	case <-time.After(within):
		s.close()
		<-ch
		return "", "", sseTimeout
	}
}

func (s *sse) next(t *testing.T, within time.Duration) (string, string) {
	t.Helper()
	name, data, got := s.read(within)
	switch got {
	case sseEOF:
		t.Fatal("stream ended while an event was expected")
	case sseTimeout:
		t.Fatalf("no event within %v", within)
	case sseEvent:
	}
	return name, data
}

func (s *sse) ended(t *testing.T, within time.Duration) {
	t.Helper()
	name, data, got := s.read(within)
	switch got {
	case sseEvent:
		t.Fatalf("stream sent %s %s instead of ending", name, data)
	case sseTimeout:
		t.Fatalf("server did not end the stream within %v", within)
	case sseEOF:
	}
}

func nextWithin(t *testing.T, st *stream, within time.Duration) (Event, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(bg, within)
	defer cancel()
	ev, ok := st.Next(ctx, nil)
	if !ok && ctx.Err() != nil {
		t.Fatalf("Next neither emitted nor ended within %v", within)
	}
	return ev, ok
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *env) emitMessage(botID, id, role, content string, relayFrom *string) {
	m := map[string]any{"id": id, "role": role, "content": content, "created_at": "t", "terminal_snapshot": "SECRET-SNAPSHOT"}
	if relayFrom != nil {
		m["relay_from"] = *relayFrom
	}
	e.bus.Emit(bg, eventbus.KindMessageAdded, map[string]any{"bot_id": botID, "message": m})
}

func TestTheEventStreamOnlyPushesTheEndUserAndTheBot(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("pub", core.ProfileRestricted)
	other, _ := e.shareBot("other", core.ProfileRestricted)
	s, st := e.openSSE(token)
	if st != 200 || s.resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal(st)
	}
	if name, data := s.next(t, 5*time.Second); name != "status" || data != `{"status":"offline"}` {
		t.Fatal(name, data)
	}
	e.emitMessage(other, "x1", "user", SharePrefix+"別人的", sp(ShareSender))
	e.emitMessage(id, "x2", "user", "主人自己打的", nil)
	e.emitMessage(id, "x3", "system", "系統", nil)
	e.emitMessage(id, "call:c1", "system", `{"type":"voice_call","lines":[{"text":"通話裡說的話"}]}`, nil)
	e.emitMessage(id, "x4", "user", "AGM 派的", sp("01OTHER"))
	ownerTurn := e.addMessage(id, nil, "user", "後台交代", nil)
	_ = ownerTurn
	hidden := e.addMessage(id, nil, "assistant", "回主人的", nil)
	e.emitMessage(id, hidden, "assistant", "回主人的", nil)
	e.emitMessage(id, "x5", "user", SharePrefix+"終端使用者", sp(ShareSender))
	name, data := s.next(t, 5*time.Second)
	var m map[string]any
	_ = json.Unmarshal([]byte(data), &m)
	if name != "message" || m["text"] != "終端使用者" || m["by"] != "share" || strings.Contains(data, "SECRET") {
		t.Fatal(name, data)
	}
	e.addMessage(id, nil, "user", SharePrefix+"再問", sp(ShareSender))
	shown := e.addMessage(id, nil, "assistant", "回分享者的", nil)
	e.emitMessage(id, shown, "assistant", "回分享者的", nil)
	if name, data := s.next(t, 5*time.Second); name != "message" || !strings.Contains(data, "回分享者的") {
		t.Fatal(name, data)
	}
	e.bus.Emit(bg, eventbus.KindMessagesRewound, map[string]any{"bot_id": id})
	if name, data := s.next(t, 5*time.Second); name != "resync" || data != "{}" {
		t.Fatal(name, data)
	}
	e.fake.status.Store(sp("working"))
	e.bus.Emit(bg, eventbus.KindBotStatus, map[string]any{"bot_id": id, "status": "working", "secret": "x"})
	if name, data := s.next(t, 5*time.Second); name != "status" || data != `{"status":"working"}` {
		t.Fatal(name, data)
	}
}

func TestOneShareCannotConsumeAllSSESlotsAndClosedStreamsReleaseItsQuota(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("quota", core.ProfileRestricted)
	_, otherTok := e.shareBot("quota-other", core.ProfileRestricted)
	streams := []*sse{}
	for i := 0; i < MaxStreamsPerShare; i++ {
		s, st := e.openSSE(token)
		if st != 200 {
			t.Fatal(i, st)
		}
		streams = append(streams, s)
	}
	if _, st := e.openSSE(token); st != 429 {
		t.Fatal(st)
	}
	if s, st := e.openSSE(otherTok); st != 200 {
		t.Fatal("別的分享仍可連", st)
	} else {
		s.close()
	}
	for _, s := range streams {
		s.close()
	}
	waitFor(t, func() bool { return e.portal.shareStreams.Active(id) == 0 && e.portal.streams.InUse() == 0 })
	waitFor(t, func() bool { return e.bus.Listeners() == 0 && kickSubscribers() == 0 })
	if e.portal.shareStreams.Keys() != 0 {
		t.Fatal("名額歸零時 key 要拿掉")
	}
	if s, st := e.openSSE(token); st != 200 {
		t.Fatal(st)
	} else {
		s.close()
	}
}

func TestGlobalStreamCapIsA503WithRetryAfter(t *testing.T) {
	e := newEnv(t)
	_, token := e.shareBot("cap", core.ProfileRestricted)
	held := []*Permit{}
	for i := 0; i < MaxStreams; i++ {
		p, _ := e.portal.streams.TryAcquire()
		held = append(held, p)
	}
	r, body := e.get("/s/" + token + "/api/events")
	if r.StatusCode != 503 || r.Header.Get("Retry-After") != "10" || !strings.Contains(body, "too_many_streams") {
		t.Fatal(r.StatusCode, body)
	}
	for _, p := range held {
		p.Release()
	}
	if e.portal.shareStreams.Keys() != 0 {
		t.Fatal("被擋下時每分享名額也要還")
	}
}

func TestARevokedTokenCannotEmitThePendingSSEStatus(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("pending-revoke", core.ProfileRestricted)
	s := e.portal.newStream(token, id, nil, nil, true)
	defer s.Close()
	if _, err := core.DisableShare(bg, e.store, id); err != nil {
		t.Fatal(err)
	}
	if ev, ok := nextWithin(t, s, 3*time.Second); ok {
		t.Fatal(ev)
	}
}

func TestARevokedTokenCannotEmitAQueuedSSEBusEvent(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("queued-revoke", core.ProfileRestricted)
	s := e.portal.newStream(token, id, nil, nil, false)
	defer s.Close()
	e.addMessage(id, nil, "user", SharePrefix+"q", sp(ShareSender))
	e.emitMessage(id, "q1", "user", SharePrefix+"q", sp(ShareSender))
	if _, err := core.DisableShare(bg, e.store, id); err != nil {
		t.Fatal(err)
	}
	if ev, ok := nextWithin(t, s, 3*time.Second); ok {
		t.Fatal(ev)
	}
}

func TestAnSSEStreamNobodyPollsDoesNotHoldTheBotLock(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("idle-stream", core.ProfileRestricted)
	s, st := e.openSSE(token)
	if st != 200 {
		t.Fatal(st)
	}
	_ = s
	ctx, cancel := context.WithTimeout(bg, 3*time.Second)
	defer cancel()
	g, err := e.locks.LockBot(ctx, id)
	if err != nil {
		t.Fatal("an idle stream must not keep the bot lock", err)
	}
	g.Unlock()
}

func TestAnUnpolledStreamRechecksBeforeStatus(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("unpolled", core.ProfileRestricted)
	s := e.portal.newStream(token, id, nil, nil, true)
	defer s.Close()
	g, err := e.locks.LockBot(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	g.Unlock()
	if _, err := core.DisableShare(bg, e.store, id); err != nil {
		t.Fatal(err)
	}
	if ev, ok := nextWithin(t, s, 3*time.Second); ok {
		t.Fatal("status 送出前要重新檢查", ev)
	}
}

func TestTheSSERecheckFiresEvenWhileOtherBotsKeepTheBusBusy(t *testing.T) {
	e := newEnv(t)
	e.portal.recheck = 300 * time.Millisecond
	id, token := e.shareBot("recheck", core.ProfileRestricted)
	other, _ := e.shareBot("noisy", core.ProfileRestricted)
	s, st := e.openSSE(token)
	if st != 200 {
		t.Fatal(st)
	}
	if name, _ := s.next(t, 5*time.Second); name != "status" {
		t.Fatal(name)
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tk := time.NewTicker(20 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				e.bus.Emit(bg, eventbus.KindBotStatus, map[string]any{"bot_id": other})
			}
		}
	}()
	if _, err := core.DisableShare(bg, e.store, id); err != nil {
		t.Fatal(err)
	}
	s.ended(t, 3*time.Second)
	waitFor(t, func() bool { return e.portal.shareStreams.Active(id) == 0 })
}

func TestAKickEndsAStreamWhoseShareWasRevoked(t *testing.T) {
	e := newEnv(t)
	e.portal.recheck = time.Hour
	id, token := e.shareBot("kicked", core.ProfileRestricted)
	s, _ := e.openSSE(token)
	s.next(t, 5*time.Second)
	if _, err := core.DisableShare(bg, e.store, id); err != nil {
		t.Fatal(err)
	}
	Kick(id)
	s.ended(t, 3*time.Second)
	waitFor(t, func() bool { return e.portal.streams.InUse() == 0 })
}

func TestALaggedReceiverResyncs(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("lag", core.ProfileRestricted)
	s := e.portal.newStream(token, id, nil, nil, false)
	defer s.Close()
	for i := 0; i < 1100; i++ {
		e.bus.Emit(bg, eventbus.KindBotStatus, map[string]any{"bot_id": "other"})
	}
	ev, ok := s.Next(bg, nil)
	if !ok || ev.Name != "resync" || string(ev.Wire()) != "event: resync\ndata: {}\n\n" {
		t.Fatal(ev, ok)
	}
}

func TestALaggedReceiverWhoseShareWasRevokedEndsInsteadOfResyncing(t *testing.T) {
	e := newEnv(t)
	e.portal.recheck = time.Hour
	id, token := e.shareBot("lag-revoked", core.ProfileRestricted)
	s := e.portal.newStream(token, id, nil, nil, false)
	defer s.Close()
	if _, err := core.DisableShare(bg, e.store, id); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1100; i++ {
		e.bus.Emit(bg, eventbus.KindBotStatus, map[string]any{"bot_id": "other"})
	}
	if ev, ok := nextWithin(t, s, 3*time.Second); ok {
		t.Fatal("lagged 之後要先重驗，撤銷了就結束而不是 resync", ev)
	}
}

func TestKeepAliveIsAComment(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("ka", core.ProfileRestricted)
	s := e.portal.newStream(token, id, nil, nil, false)
	defer s.Close()
	ka := make(chan time.Time, 1)
	ka <- time.Now()
	ev, ok := s.Next(bg, ka)
	if !ok || string(ev.Wire()) != ":\n\n" {
		t.Fatal(ev)
	}
}
