package aitext

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/voice"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

const (
	voiceLiveSessionTimeout = 120 * time.Second
	voiceLiveStartTimeout   = 10 * time.Second
	voiceLiveBatchTimeout   = 90 * time.Second
	voiceLiveMaxMessage     = 1024 * 1024
)

type voiceLiveStart struct {
	Type string `json:"type" serde:"default"`
	Mime string `json:"mime" serde:"default"`
}

type voiceLiveEnd struct {
	Type       string `json:"type" serde:"default"`
	RequestID  string `json:"request_id" serde:"default"`
	DurationMs int64  `json:"duration_ms" serde:"default"`
}

func voiceLiveTokenOK(r *http.Request, originOK func(host string, origins []string) bool) bool {
	want, ok := socketUIToken(r, originOK)
	if !ok {
		return false
	}
	if r.URL.Query().Get("ticket") != "" {
		return socketTicketOK(r, want, wsticket.PurposeVoice)
	}
	if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(want)) == 1 {
		slog.Warn("voice live: legacy ?token= authentication accepted for one release; clients should migrate to tickets")
		return true
	}
	return false
}

func socketUIToken(r *http.Request, originOK func(host string, origins []string) bool) (string, bool) {
	d := deps.Current()
	if d == nil || d.UIToken == nil {
		return "", false
	}
	if auth.CarriesChildCredentials(r.Header) || r.Header.Get("X-AM-Bot-Id") != "" || r.Header.Get("X-AM-Bot-Token") != "" {
		return "", false
	}
	if originOK == nil {
		originOK = func(host string, origins []string) bool { return access.OriginOK(host, origins, false, nil) }
	}
	if !originOK(r.Host, r.Header.Values("Origin")) {
		return "", false
	}
	want, err := d.UIToken.Current()
	return want, err == nil && want != ""
}

func socketTicketOK(r *http.Request, want string, purpose wsticket.Purpose) bool {
	d := deps.Current()
	if d == nil || d.WSTickets == nil {
		return false
	}
	tk, ok := d.WSTickets.Redeem(r.URL.Query().Get("ticket"), wsticket.Binding{Purpose: purpose, BotID: r.PathValue("id")})
	return ok && subtle.ConstantTimeCompare([]byte(tk.Token), []byte(want)) == 1
}

func voiceLive(w http.ResponseWriter, r *http.Request) {
	rt := current.Load()
	if rt == nil || rt.Voice == nil {
		deps.NotReady(w, r)
		return
	}
	if !voiceLiveTokenOK(r, rt.OriginOK) {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	botID := r.PathValue("id")
	name, label, found, err := rt.Voice.Store.Subject(r.Context(), botID)
	if err != nil || !found {
		http.Error(w, `{"error":"bot_not_found"}`, http.StatusNotFound)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(voiceLiveMaxMessage)
	ctx, cancel := context.WithTimeout(r.Context(), voiceLiveSessionTimeout)
	defer cancel()
	startCtx, startCancel := context.WithTimeout(ctx, voiceLiveStartTimeout)
	typ, data, err := conn.Read(startCtx)
	startCancel()
	if err != nil || typ != websocket.MessageText {
		_ = conn.Close(websocket.StatusPolicyViolation, "voice_live_bad_start")
		return
	}
	var start voiceLiveStart
	if serdejson.Unmarshal(data, &start) != nil || start.Type != "start" {
		_ = conn.Close(websocket.StatusPolicyViolation, "voice_live_bad_start")
		return
	}
	release, ok := rt.Voice.Runtime.TryUpload()
	if !ok {
		_ = conn.Close(websocket.StatusPolicyViolation, "voice_busy")
		return
	}
	defer release()
	liveCh := make(chan []byte, 32)
	var (
		buffered   [][]byte
		total      int
		overflow   bool
		endReached bool
		endMsg     voiceLiveEnd
	)
	readerDone := make(chan struct{})
	stopCh := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(liveCh)
		defer gosafe.Recover("aitext.voiceLive.read")
		for {
			msgType, msg, rerr := conn.Read(ctx)
			if rerr != nil {
				return
			}
			if msgType == websocket.MessageBinary {
				if total+len(msg) > voice.MaxAudioBytes {
					overflow = true
					continue
				}
				cp := append([]byte(nil), msg...)
				buffered = append(buffered, cp)
				total += len(cp)
				select {
				case liveCh <- cp:
				case <-stopCh:
				case <-ctx.Done():
					return
				}
				continue
			}
			var end voiceLiveEnd
			if serdejson.Unmarshal(msg, &end) == nil && end.Type == "end" {
				endMsg = end
				endReached = true
				return
			}
		}
	}()
	type liveResult struct {
		text string
		err  error
	}
	resultCh := make(chan liveResult, 1)
	go func() {
		res := liveResult{err: voice.ErrLiveUnavailable}
		defer func() {
			resultCh <- res
			close(stopCh)
		}()
		defer gosafe.Recover("aitext.voiceLive.stream")
		res.text, res.err = rt.Voice.StreamLive(ctx, strings.TrimSpace(start.Mime), rt.Voice.Keywords(ctx, name, label), liveCh)
	}()
	res := <-resultCh
	text, liveErr := res.text, res.err
	<-readerDone
	liveReason := ""
	switch {
	case overflow:
		liveReason = "audio_overflow"
	case liveErr != nil:
		liveReason = liveErr.Error()
	case text == "":
		liveReason = "empty_transcript"
	}
	if len(liveReason) > 200 {
		liveReason = liveReason[:200]
	}
	writeLiveFailed := func() {
		if liveReason != "" {
			writeVoiceLiveFinal(conn, ctx, map[string]any{"error": "live_failed", "reason": liveReason})
		}
	}
	if liveErr == nil && text != "" && !overflow {
		writeVoiceLiveFinal(conn, ctx, map[string]any{"text": text, "model": voice.GeminiLiveVoiceModel})
		return
	}
	if overflow || !endReached {
		writeLiveFailed()
		return
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(start.Mime)), "audio/pcm") {
		writeLiveFailed()
		return
	}
	if _, perr := voice.ParseID([]byte(endMsg.RequestID)); perr != nil {
		writeLiveFailed()
		return
	}
	audio := make([]byte, 0, total)
	for _, chunk := range buffered {
		audio = append(audio, chunk...)
	}
	if len(audio) == 0 {
		writeLiveFailed()
		return
	}
	release()
	batchCtx, batchCancel := context.WithTimeout(context.WithoutCancel(r.Context()), voiceLiveBatchTimeout)
	defer batchCancel()
	out := rt.Voice.Transcribe(batchCtx, true, botID, func(context.Context) (string, []byte, int64, error) {
		return endMsg.RequestID, audio, endMsg.DurationMs, nil
	})
	if out.Err != nil {
		var failed voice.Error
		if !errors.As(out.Err, &failed) {
			failed = voice.ErrUpstream
		}
		body := map[string]any{"error": failed.Code}
		if liveReason != "" {
			body["live_error"] = liveReason
		}
		writeVoiceLiveFinal(conn, ctx, body)
		return
	}
	body := map[string]any{"text": out.Transcript.Text, "model": out.Transcript.Model}
	if liveReason != "" {
		body["live_error"] = liveReason
	}
	writeVoiceLiveFinal(conn, ctx, body)
}

func writeVoiceLiveFinal(conn *websocket.Conn, ctx context.Context, body map[string]any) {
	raw, err := serdejson.Marshal(body)
	if err != nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = conn.Write(writeCtx, websocket.MessageText, raw)
}
