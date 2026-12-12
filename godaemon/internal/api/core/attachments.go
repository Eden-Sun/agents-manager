package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const (
	AttachMaxBytes    = 50 * 1024 * 1024
	attachBodyLimit   = AttachMaxBytes + 4096
	attachSubdir      = ".agents-manager/attachments"
	UploadConcurrency = 4
)

type AttachmentWrite struct {
	Host, ProjectDir, Dir, File, AgentPath, LocalPath string
	Local                                             bool
	Data                                              []byte
}

type AttachmentFiles interface {
	Host(ctx context.Context, name string) (local, configured bool)
	Writes(local bool) bool
	DataDir() string
	Write(ctx context.Context, w AttachmentWrite) error
	Cleanup(ctx context.Context, w AttachmentWrite)
}

var uploadSlots = make(chan struct{}, UploadConcurrency)

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/attachments", Group, deps.UserOnly, ready(uploadAttachment))
}

func uploadAttachment(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if m, ok := rt.Attach.(ports.ModeMarker); !ok || m.PortMode() != ports.ModeReplay {
		writeErr(w, notWired("attachments"))
		return
	}
	select {
	case uploadSlots <- struct{}{}:
		defer func() { <-uploadSlots }()
	default:
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too_many_uploads", "message": "同時上傳的附件太多，請稍後重試", "max": UploadConcurrency})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, attachBodyLimit+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "message": "Failed to buffer the request body: " + err.Error()})
		return
	}
	if len(body) > attachBodyLimit {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = io.WriteString(w, "Failed to buffer the request body: length limit exceeded")
		return
	}
	a, err := uploadBody(r.Context(), rt, r.PathValue("id"), r.URL.RawQuery, r.Header.Values("Content-Type"), body)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func uploadBody(ctx context.Context, rt *Runtime, id, rawQuery string, contentType []string, body []byte) (map[string]any, error) {
	if len(body) == 0 {
		return nil, bad("attachment is empty")
	}
	if len(body) > AttachMaxBytes {
		return nil, bad(fmt.Sprintf("attachment is %d bytes; the limit is %d", len(body), AttachMaxBytes))
	}
	bot, project, err := liveBotProject(ctx, rt.Store, id)
	if err != nil {
		return nil, up(err)
	}
	if bot == nil || project == nil {
		return nil, notFound("bot")
	}
	name := strings.TrimSpace(formQuery(rawQuery)["name"])
	if name == "" {
		name = "file"
	}
	mime := ""
	if len(contentType) > 0 && headerText(contentType[0]) {
		mime = contentType[0]
		if i := strings.IndexByte(mime, ';'); i >= 0 {
			mime = mime[:i]
		}
		mime = strings.TrimSpace(mime)
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	a, err := saveAttachment(ctx, rt, id, name, mime, body)
	if err != nil {
		var lc *ports.LcError
		if errors.As(err, &lc) {
			return nil, lc
		}
		return nil, upMsg(err.Error())
	}
	return a, nil
}

func liveBotProject(ctx context.Context, s *db.CoreStore, id string) (*db.Bot, *db.Project, error) {
	var bot *db.Bot
	var project *db.Project
	err := s.Read(func(q db.CoreConn) error {
		var err error
		if bot, err = db.Fetch[db.Bot](ctx, q, id); err != nil || bot == nil || bot.DeletedAt != nil {
			bot = nil
			return err
		}
		if project, err = db.Fetch[db.Project](ctx, q, bot.ProjectID); err != nil || project == nil || project.DeletedAt != nil {
			project = nil
		}
		return err
	})
	return bot, project, err
}

func saveAttachment(ctx context.Context, rt *Runtime, botID, name, mime string, data []byte) (map[string]any, error) {
	if len(data) == 0 {
		return nil, errors.New("attachment is empty")
	}
	if len(data) > AttachMaxBytes {
		return nil, fmt.Errorf("attachment is %d bytes; the limit is %d", len(data), AttachMaxBytes)
	}
	bot, project, err := liveBotProject(ctx, rt.Store, botID)
	if err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, errors.New("no such bot")
	}
	if project == nil {
		return nil, errors.New("no such project")
	}
	name = attachCleanName(name)
	id := db.NewULID()
	file := id + "-" + attachSafeStem(name) + "." + attachExtFor(name, mime)
	projectDir := strings.TrimRight(project.Path, "/")
	dir := projectDir + "/" + attachSubdir
	agentPath := dir + "/" + file
	local, configured := rt.Attach.Host(ctx, project.Host)
	if !configured {
		return nil, fmt.Errorf("host `%s` is not configured", project.Host)
	}
	if !rt.Attach.Writes(local) {
		return nil, notWired("attachments_remote_host")
	}
	localPath := agentPath
	if !local {
		if !ports.ValidID(botID) {
			return nil, fmt.Errorf("invalid bot id `%s` (must match [A-Za-z0-9_-]{1,64})", botID)
		}
		localPath = filepath.Join(rt.Attach.DataDir(), "attachments", botID, file)
	}
	if err := execSQL(ctx, rt.Store, `INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, state, created_at)
         VALUES (?,?,?,?,?,?,?,?,'staging',?)`, id, botID, name, mime, len(data), localPath, agentPath, project.Host, db.Now()); err != nil {
		return nil, err
	}
	wr := AttachmentWrite{Host: project.Host, ProjectDir: projectDir, Dir: dir, File: file, AgentPath: agentPath, LocalPath: localPath, Local: local, Data: data}
	if err := rt.Attach.Write(ctx, wr); err != nil {
		rt.Attach.Cleanup(ctx, wr)
		_ = execSQL(ctx, rt.Store, "UPDATE attachments SET state = 'failed' WHERE id = ?", id)
		return nil, err
	}
	if err := execSQL(ctx, rt.Store, "UPDATE attachments SET state = 'ready' WHERE id = ?", id); err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "name": name, "mime": mime, "size": int64(len(data)), "path": agentPath}, nil
}

func headerText(v string) bool {
	for i := 0; i < len(v); i++ {
		if c := v[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	return true
}

func formQuery(raw string) map[string]string {
	out := map[string]string{}
	for _, seq := range strings.Split(raw, "&") {
		if seq == "" {
			continue
		}
		k, v, _ := strings.Cut(seq, "=")
		out[formDecode(k)] = formDecode(v)
	}
	return out
}

func formDecode(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '+':
			b = append(b, ' ')
		case c == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]):
			b = append(b, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
		default:
			b = append(b, c)
		}
	}
	return utf8lossy.String(b)
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c >= 'a':
		return c - 'a' + 10
	case c >= 'A':
		return c - 'A' + 10
	}
	return c - '0'
}

func attachExtFor(name, mime string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		var e strings.Builder
		for _, r := range name[i+1:] {
			if e.Len() == 8 {
				break
			}
			if r < utf8.RuneSelf && (r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
				e.WriteRune(r)
			}
		}
		if e.Len() > 0 {
			return strings.ToLower(e.String())
		}
	}
	switch mime {
	case "image/png":
		return "png"
	case "image/jpeg":
		return "jpg"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	case "image/svg+xml":
		return "svg"
	case "image/heic":
		return "heic"
	case "image/bmp":
		return "bmp"
	case "application/pdf":
		return "pdf"
	case "application/json":
		return "json"
	case "application/zip":
		return "zip"
	case "text/plain":
		return "txt"
	case "text/markdown":
		return "md"
	case "text/csv":
		return "csv"
	case "text/html":
		return "html"
	}
	return "bin"
}

func attachCleanName(name string) string {
	var b strings.Builder
	n := 0
	for _, r := range name {
		if n == 255 {
			break
		}
		if unicode.IsControl(r) || r == '\u200E' || r == '\u200F' || r >= '\u202A' && r <= '\u202E' || r >= '\u2066' && r <= '\u2069' {
			continue
		}
		b.WriteRune(r)
		n++
	}
	if cleaned := strings.TrimSpace(b.String()); cleaned != "" {
		return cleaned
	}
	return "file"
}

func attachSafeStem(name string) string {
	base := name[strings.LastIndexByte(name, '/')+1:]
	stem := base
	if i := strings.LastIndexByte(base, '.'); i >= 0 {
		stem = base[:i]
	}
	var b strings.Builder
	for _, r := range stem {
		if r < utf8.RuneSelf && (r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	trimmed := strings.Trim(b.String(), "-")
	if trimmed == "" {
		return "file"
	}
	if len(trimmed) > 48 {
		trimmed = trimmed[:48]
	}
	return trimmed
}
