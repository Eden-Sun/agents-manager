package miscreads

import (
	"context"
	"encoding/base64"
	"net/http"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

type noPush struct{}

func (noPush) PortMode() ports.Mode { return ports.ModeLive }

func (noPush) PostPush(context.Context, ports.PushHTTPRequest) (ports.PushHTTPResponse, error) {
	return ports.PushHTTPResponse{}, ports.NewPortError(ports.PortUnavailable, "唯讀路由不送推播")
}

func existingPublicKey(ctx context.Context, dir string) (string, bool) {
	raw, err := localfs.New().ReadFile(ctx, filepath.Join(dir, "vapid.json"), 0)
	if err != nil || !utf8.Valid(raw) {
		return "", false
	}
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return "", false
	}
	file, _ := v.(map[string]any)
	encoded, _ := file["private_key"].(string)
	if encoded == "" || strings.ContainsAny(encoded, "\r\n") {
		return "", false
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return "", false
	}
	sk, err := webpush.ParsePrivateKeyBytes(key)
	if err != nil {
		return "", false
	}
	pub, err := webpush.PublicKeyB64(sk)
	return pub, err == nil
}

func vapidKey(w http.ResponseWriter, r *http.Request) {
	d := deps.Current()
	pub, ok := existingPublicKey(r.Context(), d.DataDir)
	if !ok && d.Live {
		created, err := webpush.PublicKeyFor(r.Context(), localfs.New(), d.DataDir)
		if err != nil {
			writeErr(w, upstream(err))
			return
		}
		pub, ok = created, true
	}
	if !ok {
		deps.Proxy(w, r)
		return
	}
	write(w, http.StatusOK, map[string]any{"public_key": pub})
}

func servePush(read func(*webpush.Service, context.Context, auth.Principal) (map[string]any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.FromContext(r.Context())
		svc, err := webpush.New(webpush.Deps{DataDir: deps.Current().DataDir, FS: localfs.New(), HTTP: noPush{}, Clock: core.NewLiveClock()})
		if err != nil {
			writeErr(w, upstream(err))
			return
		}
		body, err := read(svc, r.Context(), p)
		if err != nil {
			writeErr(w, err)
			return
		}
		write(w, http.StatusOK, body)
	}
}

var (
	subscriptions = servePush((*webpush.Service).ListSubscriptions)
	pushSettings  = servePush((*webpush.Service).GetSettings)
)
