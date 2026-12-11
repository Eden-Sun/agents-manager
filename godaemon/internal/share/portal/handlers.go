package portal

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

func (p *Portal) page(w http.ResponseWriter, r *http.Request) {
	_, g, ok := p.authorizedBot(w, r, r.PathValue("token"))
	if !ok {
		return
	}
	defer g.Unlock()
	if p.d.Page != nil {
		if body, ctype, ok := p.d.Page(r.Context()); ok {
			w.Header().Set("Content-Type", ctype)
			_, _ = w.Write(body)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, placeholderPage)
}

func (p *Portal) botName(r *http.Request, botID string) (string, bool, error) {
	var name string
	found := false
	err := p.d.Store.Read(func(q db.CoreConn) error {
		b, err := db.Fetch[db.Bot](r.Context(), q, botID)
		if err != nil || b == nil {
			return err
		}
		name, found = b.Name, true
		return nil
	})
	return name, found, err
}

func (p *Portal) info(w http.ResponseWriter, r *http.Request) {
	botID, g, ok := p.authorizedBot(w, r, r.PathValue("token"))
	if !ok {
		return
	}
	defer g.Unlock()
	name, found, err := p.botName(r, botID)
	switch {
	case err != nil:
		unavailable(w)
	case !found:
		notFound(w)
	default:
		status, err := p.d.Env.ShareStatus(r.Context(), botID)
		if errors.Is(err, admin.ErrNotWired) {
			notWired(w, "bot links")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"bot_name": name, "status": status})
	}
}

func singleQuery(r *http.Request, key string) (string, bool, bool) {
	v, present := r.URL.Query()[key]
	if !present {
		return "", false, true
	}
	if len(v) != 1 {
		return "", true, false
	}
	return v[0], true, true
}

type row struct {
	id, role, content, at string
	att, relay            *string
}

func (p *Portal) listMessages(w http.ResponseWriter, r *http.Request) {
	before, hasBefore, ok1 := singleQuery(r, "before")
	limitRaw, hasLimit, ok2 := singleQuery(r, "limit")
	limit := int64(100)
	if hasLimit {
		n, err := strconv.ParseInt(limitRaw, 10, 64)
		if err != nil {
			ok2 = false
		}
		limit = n
	}
	if !ok1 || !ok2 {
		http.Error(w, "Failed to deserialize query string", http.StatusBadRequest)
		return
	}
	botID, g, ok := p.authorizedBot(w, r, r.PathValue("token"))
	if !ok {
		return
	}
	defer g.Unlock()
	ctx := r.Context()
	conv, err := db.EnsureConversationID(ctx, p.d.Store, botID)
	if err != nil {
		unavailable(w)
		return
	}
	limit = min(max(limit, 1), 200)
	cursor := int64(math.MaxInt64)
	if hasBefore && before != "" {
		found := false
		err := p.d.Store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, sqlCursor, before, conv)
			if err != nil {
				return err
			}
			defer rows.Close()
			if rows.Next() {
				found = true
				if err := rows.Scan(&cursor); err != nil {
					return err
				}
			}
			return rows.Err()
		})
		switch {
		case err != nil:
			unavailable(w)
			return
		case !found:
			bad(w, "bad_cursor", "before 不是這段對話裡的訊息")
			return
		}
	}
	var rows []row
	err = p.d.Store.Read(func(q db.CoreConn) error {
		rs, err := q.QueryContext(ctx, strings.Replace(sqlListTpl, "{VISIBLE_SQL}", VisibleSQL, 1), conv, cursor, limit+1)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var x row
			if err := rs.Scan(&x.id, &x.role, &x.content, &x.att, &x.relay, &x.at); err != nil {
				return err
			}
			rows = append(rows, x)
		}
		return rs.Err()
	})
	if err != nil {
		unavailable(w)
		return
	}
	hasMore := int64(len(rows)) > limit
	if hasMore {
		rows = rows[:limit]
	}
	msgs := make([]any, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		x := rows[i]
		msgs = append(msgs, PublicMessage(x.id, x.role, x.content, x.att, x.relay, x.at))
	}
	name, found, err := p.botName(r, botID)
	if err != nil || !found {
		unavailable(w)
		return
	}
	status, err := p.d.Env.ShareStatus(ctx, botID)
	if errors.Is(err, admin.ErrNotWired) {
		notWired(w, "bot links")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bot_name": name, "status": status, "messages": msgs, "has_more": hasMore})
}

type sendIn struct {
	text        string
	crid        string
	attachments []string
}

func decodeSend(raw []byte) (sendIn, int) {
	var in sendIn
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return in, http.StatusBadRequest
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return in, http.StatusUnprocessableEntity
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, _ := dec.Token()
		key, _ := tok.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return in, http.StatusBadRequest
		}
		switch key {
		case "text", "client_request_id", "attachments":
		default:
			continue
		}
		if seen[key] {
			return in, http.StatusUnprocessableEntity
		}
		seen[key] = true
		switch key {
		case "text":
			if !decodeStr(v, &in.text) {
				return in, http.StatusUnprocessableEntity
			}
		case "client_request_id":
			if !decodeStr(v, &in.crid) {
				return in, http.StatusUnprocessableEntity
			}
		case "attachments":
			var list []json.RawMessage
			if len(v) == 0 || v[0] != '[' || json.Unmarshal(v, &list) != nil {
				return in, http.StatusUnprocessableEntity
			}
			in.attachments = make([]string, 0, len(list))
			for _, e := range list {
				var s string
				if !decodeStr(e, &s) {
					return in, http.StatusUnprocessableEntity
				}
				in.attachments = append(in.attachments, s)
			}
		}
	}
	if !seen["text"] || !seen["client_request_id"] {
		return in, http.StatusUnprocessableEntity
	}
	return in, 0
}

func decodeStr(raw json.RawMessage, dst *string) bool {
	return len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, dst) == nil
}

func jsonContentType(h http.Header) bool {
	mt, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		return false
	}
	return mt == "application/json" || (strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"))
}

func cridOK(crid string) bool {
	if crid == "" || len(crid) > 64 {
		return false
	}
	for _, r := range crid {
		if !isASCIIAlnum(r) && !strings.ContainsRune("-_.:", r) {
			return false
		}
	}
	return true
}

func cleanShareText(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r == '\t' {
			r = ' '
		}
		if isControl(r) && r != '\n' {
			continue
		}
		b.WriteRune(r)
	}
	return trimRust(b.String())
}

func (p *Portal) sendMessage(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if !jsonContentType(r.Header) {
		http.Error(w, "Expected request with `Content-Type: application/json`", http.StatusUnsupportedMediaType)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, SendBodyLimit+1))
	if err != nil {
		http.Error(w, "Failed to buffer the request body", http.StatusBadRequest)
		return
	}
	if len(raw) > SendBodyLimit {
		http.Error(w, "length limit exceeded", http.StatusRequestEntityTooLarge)
		return
	}
	in, status := decodeSend(raw)
	if status != 0 {
		http.Error(w, "Failed to deserialize the JSON body", status)
		return
	}
	botID, ok := p.botFor(w, r, token)
	if !ok {
		return
	}
	raceHit("share_send_after_bot_for", botID)
	crid := trimRust(in.crid)
	if !cridOK(crid) {
		bad(w, "bad_client_request_id", "client_request_id 要 1～64 個 [A-Za-z0-9-_.:]")
		return
	}
	text := cleanShareText(in.text)
	if utf8.RuneCountInString(text) > MaxTextChars {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "text_too_long", "max_chars": MaxTextChars})
		return
	}
	if len(in.attachments) > MaxAttachments {
		bad(w, "too_many_attachments", "一則最多 "+strconv.Itoa(MaxAttachments)+" 個附件")
		return
	}
	if text == "" && len(in.attachments) == 0 {
		bad(w, "empty", "沒有內容")
		return
	}
	for _, a := range in.attachments {
		if !StoredNameOK(a) {
			bad(w, "unknown_attachment", "附件不存在（請重新上傳）")
			return
		}
	}
	if wait, limited := p.limits.Take(botID, "message", MessagesPerMin, time.Minute); limited {
		tooMany(w, wait, "message")
		return
	}
	ctx := r.Context()
	full, err := p.d.Env.StorageFull(ctx, botID)
	switch {
	case errors.Is(err, admin.ErrNotWired):
		notWired(w, "remote share quota")
		return
	case err != nil:
		unavailable(w)
		return
	case full:
		writeJSON(w, http.StatusInsufficientStorage, map[string]any{"error": "share_storage_full", "message": "空間滿了，請跟分享給你的人說一聲"})
		return
	}
	switch p.d.Env.CheckAttachments(ctx, botID, in.attachments) {
	case AttachAllPresent:
	case AttachMissing:
		bad(w, "unknown_attachment", "附件不存在（請重新上傳）")
		return
	case AttachNotWired:
		notWired(w, "share host")
		return
	case AttachUnavailable:
		unavailable(w)
		return
	default:
		unavailable(w)
		return
	}
	g, f := p.authorityLock(ctx, token, botID)
	if f != authOK {
		writeAuthFail(w, f)
		return
	}
	composed := SharePrefix + text
	if len(in.attachments) > 0 {
		lines := make([]string, len(in.attachments))
		for i, a := range in.attachments {
			lines[i] = "- inbox/" + a
		}
		composed += "\n\n" + AttachMark + "\n" + strings.Join(lines, "\n")
	}
	g.Unlock()
	out := p.d.Env.SendShareMessage(ctx, botID, composed, "share:"+crid, token)
	switch out.Kind {
	case SendAccepted:
		writeJSON(w, http.StatusOK, map[string]any{"accepted": true, "message_id": out.MessageID, "delivery": out.Delivery})
	case SendNotFound:
		notFound(w)
	case SendConflict:
		slog.Info("share message not accepted", "bot", botID, "detail", out.Detail)
		writeJSON(w, http.StatusConflict, map[string]any{"error": "not_accepted", "message": "上一則還在等回覆，等它回完再送"})
	case SendNotWired:
		notWired(w, out.Detail)
	case SendFailed:
		slog.Warn("share message failed", "bot", botID, "error", out.Detail)
		unavailable(w)
	default:
		slog.Warn("share message failed", "bot", botID, "error", out.Detail)
		unavailable(w)
	}
}

func CheckListen(listen string, mainPort uint16) (netip.AddrPort, error) {
	ap, err := netip.ParseAddrPort(trimRust(listen))
	if err != nil {
		return netip.AddrPort{}, errors.New("`" + listen + "` is not ip:port (" + err.Error() + ")")
	}
	addr := ap.Addr()
	if addr.Zone() != "" || addr.Is4In6() || !addr.IsLoopback() {
		return netip.AddrPort{}, errors.New("must be a loopback address (127.0.0.1 / ::1); expose it with tailscale funnel")
	}
	if ap.Port() == mainPort || ap.Port() == 0 {
		return netip.AddrPort{}, errors.New("must be its own port, not the management API's")
	}
	return ap, nil
}
