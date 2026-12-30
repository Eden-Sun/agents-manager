package aitext

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

const (
	voiceCallStartTimeout = 10 * time.Second
	voiceCallWriteTimeout = 5 * time.Second
	voiceCallAccessCheck  = 2 * time.Second
	voiceCallMaxText      = 1024
	voiceCallMaxMessage   = 4096
)

var voiceCallIdle = 15 * time.Second

var errVoiceCallText = errors.New("voice call: text message too long")

type voiceCallMessage struct {
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	On        *bool  `json:"on"`
	Mic       *int64 `json:"mic"`
	Ticket    *int64 `json:"ticket"`
	Socket    *int64 `json:"socket"`
	Confirm   bool   `json:"confirm"`
	Heartbeat bool   `json:"heartbeat"`

	PlayedMs json.RawMessage `json:"played_ms"`
}

func voiceCall(w http.ResponseWriter, r *http.Request) {
	rt := current.Load()
	if rt == nil || rt.Calls == nil {
		deps.NotReady(w, r)
		return
	}
	token, ok := socketUIToken(r, rt.OriginOK)
	if !ok || !socketTicketOK(r, token, wsticket.PurposeCall) {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(voiceCallMaxMessage)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	call, link, beats, final := openVoiceCall(ctx, rt.Calls, conn, r.PathValue("id"))
	if final != nil {
		endVoiceCall(ctx, conn, *final)
		return
	}
	defer call.Detach(link)
	go func() {
		defer gosafe.Recover("voice call input")
		defer cancel()
		readVoiceCall(ctx, conn, call, link, beats)
	}()
	stillOK := func() bool {
		now, ok := socketUIToken(r, rt.OriginOK)
		return ok && now == token
	}
	if writeVoiceCall(ctx, conn, call, link, stillOK) {
		endVoiceCall(context.WithoutCancel(ctx), conn, link.Final())
	}
}

func openVoiceCall(ctx context.Context, calls VoiceCalls, conn *websocket.Conn, botID string) (*voicecall.Call, *voicecall.Link, bool, *voicecall.Ended) {
	startCtx, cancel := context.WithTimeout(ctx, voiceCallStartTimeout)
	defer cancel()
	bad := voicecall.NewEnded(voicecall.EndBadMessage, "")
	opened := time.Now()
	typ, data, err := conn.Read(startCtx)
	if err != nil {
		return nil, nil, false, &bad
	}
	received := time.Now()
	var first voiceCallMessage
	if typ != websocket.MessageText || json.Unmarshal(data, &first) != nil {
		return nil, nil, false, &bad
	}
	var call *voicecall.Call
	var link *voicecall.Link
	var no *voicecall.Refusal
	switch first.Type {
	case "start":
		if call, link, no = calls.Start(ctx, botID); call != nil {
			call.Phone(received, received.Sub(opened), first.Mic, first.Ticket, first.Socket)
		}
	case "resume":
		call, link, no = calls.Resume(botID, first.CallID, first.Confirm)
	default:
		return nil, nil, false, &bad
	}
	if no != nil {
		end := voicecall.NewEnded(no.Reason, no.Detail)
		return nil, nil, false, &end
	}
	return call, link, first.Heartbeat, nil
}

func readVoiceCall(ctx context.Context, conn *websocket.Conn, call *voicecall.Call, link *voicecall.Link, beats bool) {
	for {
		var rctx context.Context
		var stop context.CancelFunc
		if beats {
			rctx, stop = context.WithTimeout(ctx, voiceCallIdle)
		} else {
			rctx, stop = context.WithCancel(ctx)
		}
		typ, data, err := conn.Read(rctx)
		stop()
		if err != nil {
			if errors.Is(err, websocket.ErrMessageTooBig) {
				call.EndFrom(link, voicecall.EndBadMessage)
			}
			return
		}
		if typ == websocket.MessageBinary {
			if !call.Mic(link, data, time.Now()) {
				call.EndFrom(link, voicecall.EndBadAudio)
				<-ctx.Done()
				return
			}
			continue
		}
		var m voiceCallMessage
		if err = json.Unmarshal(data, &m); len(data) > voiceCallMaxText {
			err = errVoiceCallText
		}
		switch {
		case err == nil && m.Type == "hangup":
			call.EndFrom(link, voicecall.EndHangup)
			<-ctx.Done()
			return
		case err == nil && m.Type == "mute" && m.On != nil:
			call.Mute(ctx, link, *m.On)
		case err == nil && m.Type == "heartbeat":
			call.Alive(link)
			if ms, err := strconv.ParseInt(string(m.PlayedMs), 10, 64); err == nil {
				call.Played(link, ms)
			}
		case err == nil && m.Type == "hold":
			call.Hold(link)
			return
		default:
			call.EndFrom(link, voicecall.EndBadMessage)
			<-ctx.Done()
			return
		}
	}
}

func writeVoiceCall(ctx context.Context, conn *websocket.Conn, call *voicecall.Call, link *voicecall.Link, stillOK func() bool) (ended bool) {
	check := time.NewTicker(voiceCallAccessCheck)
	defer check.Stop()
	inLine := false
	for {
		select {
		case <-ctx.Done():
			return false
		case <-link.Closed:
			return true
		case event := <-link.Events:
			if !sendVoiceCallJSON(ctx, conn, event) {
				return false
			}
		case <-check.C:
			if !stillOK() {
				return false
			}
		case <-call.SpeakerReady():
			for {
				frame, line, ok := call.SpeakerTagged()
				if !ok {
					break
				}
				if line != inLine {
					code := voicecall.NoticeLineStart
					if !line {
						code = voicecall.NoticeLineEnd
					}
					if !sendVoiceCallJSON(ctx, conn, voicecall.Notice{Type: "notice", Code: code}) {
						return false
					}
					inLine = line
				}
				if !sendVoiceCall(ctx, conn, websocket.MessageBinary, frame) {
					return false
				}
			}
		}
	}
}

func endVoiceCall(ctx context.Context, conn *websocket.Conn, end voicecall.Ended) {
	if sendVoiceCallJSON(ctx, conn, end) {
		_ = conn.Close(websocket.StatusNormalClosure, end.Reason)
	}
}

func sendVoiceCallJSON(ctx context.Context, conn *websocket.Conn, v any) bool {
	raw, err := json.Marshal(v)
	return err == nil && sendVoiceCall(ctx, conn, websocket.MessageText, raw)
}

func sendVoiceCall(ctx context.Context, conn *websocket.Conn, typ websocket.MessageType, data []byte) bool {
	ctx, cancel := context.WithTimeout(ctx, voiceCallWriteTimeout)
	defer cancel()
	return conn.Write(ctx, typ, data) == nil
}

func postVoiceCallHangup(rt *Runtime, _ bool, w http.ResponseWriter, r *http.Request) {
	if !rt.Calls.HangUpCall(r.PathValue("id"), r.PathValue("call_id")) {
		http.Error(w, `{"error":"call_gone"}`, http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func getVoiceCallHold(w http.ResponseWriter, r *http.Request) {
	rt := current.Load()
	if rt == nil || rt.Calls == nil {
		deps.NotReady(w, r)
		return
	}
	h, ok := rt.Calls.HoldStatus(r.PathValue("id"), r.PathValue("call_id"))
	if !ok {
		http.Error(w, `{"error":"call_gone"}`, http.StatusNotFound)
		return
	}
	raw, err := json.Marshal(h)
	writeRaw(w, http.StatusOK, raw, err)
}
