package misc

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
)

const (
	localHost        = "local"
	maxBody          = 2 << 20
	modelModeMessage = "全域模型用法模式已廢棄，不再生效。"
)

type mkdirBody struct {
	Host   *string
	Parent *string
	Name   string
}

func serve(fn func(http.ResponseWriter, *http.Request, deps.Deps)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := *deps.Current()
		fn(w, r, d)
	})
}

func guard(fn func(http.ResponseWriter, *http.Request, deps.Deps)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !deps.P2GroupEnabled("misc") {
			deps.Proxy(w, r)
			return
		}
		d := *deps.Current()
		fn(w, r, d)
	})
}

func jsonContentType(h http.Header) bool {
	mt, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		return false
	}
	return mt == "application/json" || (strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"))
}

func bufferBody(r *http.Request) ([]byte, bool) {
	if r.Body == nil {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	rest := r.Body
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), rest), rest}
	return raw, err == nil && len(raw) <= maxBody
}

func hasSurrogateEscape(raw []byte) bool {
	for i := 0; i+5 < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		if raw[i+1] == '\\' {
			i++
			continue
		}
		if (raw[i+1] == 'u' || raw[i+1] == 'U') && (raw[i+2] == 'd' || raw[i+2] == 'D') {
			c := raw[i+3]
			if (c >= '8' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
				return true
			}
		}
	}
	return false
}

func validJSONValue(r *http.Request) bool {
	if !jsonContentType(r.Header) {
		return false
	}
	raw, ok := bufferBody(r)
	if !ok || !utf8.Valid(raw) || !json.Valid(raw) || hasSurrogateEscape(raw) {
		return false
	}
	var v any
	return json.Unmarshal(raw, &v) == nil
}

func decodeMkdirBody(r *http.Request) (mkdirBody, bool) {
	var b mkdirBody
	if !jsonContentType(r.Header) {
		return b, false
	}
	raw, ok := bufferBody(r)
	if !ok || !utf8.Valid(raw) || !json.Valid(raw) || hasSurrogateEscape(raw) {
		return b, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return b, false
	}
	seen := map[string]bool{}
	hasName := false
	for dec.More() {
		tok, err := dec.Token()
		key, isString := tok.(string)
		if err != nil || !isString || seen[key] {
			return b, false
		}
		seen[key] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return b, false
		}
		switch key {
		case "host":
			s, ok := decodeOptString(value)
			if !ok {
				return b, false
			}
			b.Host = s
		case "parent":
			s, ok := decodeOptString(value)
			if !ok {
				return b, false
			}
			b.Parent = s
		case "name":
			s, ok := decodeString(value)
			if !ok {
				return b, false
			}
			b.Name = s
			hasName = true
		default:
			return b, false
		}
	}
	return b, hasName
}

func decodeString(raw []byte) (string, bool) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil || strings.ContainsRune(s, utf8.RuneError) {
		return "", false
	}
	return s, true
}

func decodeOptString(raw []byte) (*string, bool) {
	if string(raw) == "null" {
		return nil, true
	}
	s, ok := decodeString(raw)
	if !ok {
		return nil, false
	}
	return &s, true
}

func validQuery(r *http.Request) (url.Values, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, false
	}
	for k, vals := range q {
		if !utf8.ValidString(k) || len(vals) > 1 {
			return nil, false
		}
		for _, v := range vals {
			if !utf8.ValidString(v) {
				return nil, false
			}
		}
	}
	return q, true
}

func putModelMode(w http.ResponseWriter, r *http.Request, _ deps.Deps) {
	if !validJSONValue(r) {
		deps.Proxy(w, r)
		return
	}
	apierr.JSON(w, http.StatusConflict, map[string]any{
		"error":     "deprecated",
		"effective": false,
		"message":   modelModeMessage,
	})
}

func resolveHost(host *string) string {
	if host == nil || strings.TrimSpace(*host) == "" {
		return localHost
	}
	return *host
}

func listDirs(w http.ResponseWriter, r *http.Request, d deps.Deps) {
	q, ok := validQuery(r)
	if !ok {
		deps.Proxy(w, r)
		return
	}
	host := q.Get("host")
	if strings.TrimSpace(host) == "" {
		host = localHost
	}
	if host != localHost {
		deps.Proxy(w, r)
		return
	}
	var rawPath *string
	if q.Has("path") {
		p := q.Get("path")
		rawPath = &p
	}
	hiddenVal := q.Get("hidden")
	hidden := hiddenVal == "1" || hiddenVal == "true" || hiddenVal == "yes"

	home := homeDir()
	raw, e := expandDirPath(rawPath, home)
	if e != nil {
		e.Write(w)
		return
	}
	path, err := canonicalize(raw)
	if err != nil {
		badRequest(raw + ": " + rustio.Format(err)).Write(w)
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		badRequest(raw + " is not a directory").Write(w)
		return
	}
	canonHome, err := canonicalize(home)
	if err != nil {
		canonHome = home
	}
	canonData, err := canonicalize(d.DataDir)
	if err != nil {
		canonData = d.DataDir
	}
	if fsDirDenied(path, canonHome, canonData) {
		apierr.JSON(w, http.StatusForbidden, map[string]any{
			"error":  "forbidden",
			"reason": "directory_not_browsable",
		})
		return
	}
	entries, truncated, err := localDirEntries(path, hidden)
	if err != nil {
		badRequest(raw + ": " + rustio.Format(err)).Write(w)
		return
	}
	var parent *string
	if path != "/" {
		p := filepath.Dir(path)
		parent = &p
	}
	apierr.JSON(w, http.StatusOK, map[string]any{
		"path":      path,
		"parent":    parent,
		"home":      home,
		"entries":   entries,
		"truncated": truncated,
	})
}

func makeDir(w http.ResponseWriter, r *http.Request, d deps.Deps) {
	b, ok := decodeMkdirBody(r)
	if !ok {
		deps.Proxy(w, r)
		return
	}
	host := resolveHost(b.Host)
	if host != localHost {
		deps.Proxy(w, r)
		return
	}
	name, e := checkNewDirName(b.Name)
	if e != nil {
		e.Write(w)
		return
	}
	home := homeDir()
	raw, e := expandDirPath(b.Parent, home)
	if e != nil {
		e.Write(w)
		return
	}
	parent, err := canonicalize(raw)
	if err != nil {
		badRequest(raw + ": " + rustio.Format(err)).Write(w)
		return
	}
	info, err := os.Stat(parent)
	if err != nil || !info.IsDir() {
		badRequest(raw + " is not a directory").Write(w)
		return
	}
	canonHome, err := canonicalize(home)
	if err != nil {
		canonHome = home
	}
	canonData, err := canonicalize(d.DataDir)
	if err != nil {
		canonData = d.DataDir
	}
	target := filepath.Join(parent, name)
	if fsDirDenied(parent, canonHome, canonData) || fsDirDenied(target, canonHome, canonData) {
		apierr.JSON(w, http.StatusForbidden, map[string]any{
			"error":  "forbidden",
			"reason": "directory_not_browsable",
		})
		return
	}
	err = localMakeDir(parent, name)
	if err == nil {
		apierr.JSON(w, http.StatusOK, map[string]any{
			"path":   target,
			"name":   name,
			"parent": parent,
		})
		return
	}
	if isAlreadyExists(err) {
		apierr.JSON(w, http.StatusConflict, map[string]any{
			"error":   "conflict",
			"reason":  "already_exists",
			"name":    name,
			"parent":  parent,
			"message": "`" + name + "` already exists in " + parent + "; pick another name or choose that folder",
		})
		return
	}
	badRequest("cannot create " + target + ": " + rustio.Format(err)).Write(w)
}

func getAttachment(w http.ResponseWriter, r *http.Request, d deps.Deps) {
	id := r.PathValue("id")
	if !utf8.ValidString(id) || id == "" {
		deps.Proxy(w, r)
		return
	}
	mimeType, data, generated, err := readAttachmentForPreview(r.Context(), d.DB, d.DataDir, id)
	if err != nil {
		slog.Warn("attachment read failed", "attachment", id, "error", err)
		apierr.JSON(w, http.StatusNotFound, map[string]any{
			"error": "not_found",
			"what":  "attachment",
		})
		return
	}
	served := servedMIME(mimeType)
	disposition := "attachment"
	if isInline(served) {
		disposition = "inline"
	}
	cacheControl := "private, max-age=31536000"
	if generated {
		cacheControl = "private, no-store"
	}
	w.Header().Set("Content-Type", served)
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func init() {
	deps.RouteWrite(http.MethodPut, "/api/model-mode", "misc", deps.UserAndProxiedBot, serve(putModelMode))
	deps.Route("/api/fs/dirs", deps.UserAndProxiedBot, guard(listDirs))
	deps.RouteWrite(http.MethodPost, "/api/fs/dirs", "misc", deps.UserAndProxiedBot, serve(makeDir))
	deps.Route("/api/attachments/{id}", deps.UserAndProxiedBot, guard(getAttachment))
}
