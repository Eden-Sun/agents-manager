package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	pv "github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
)

func init() {
	deps.RouteGroup("/api/bots/{id}/preview", "preview", deps.UserAndBot, http.HandlerFunc(serveGet))
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/preview", "preview", deps.UserAndBot, http.HandlerFunc(serveStart))
	deps.RouteWrite(http.MethodDelete, "/api/bots/{id}/preview", "preview", deps.UserAndBot, http.HandlerFunc(serveStop))
}

const MaxStartBody = 2 << 20

type startBody struct {
	Mode *string `json:"mode"`
	Port *uint16 `json:"port"`
	Dir  *string `json:"dir"`
	PID  *int32  `json:"pid"`
}

func ParseStartReq(body []byte) (pv.StartReq, error) {
	if len(bytes.Trim(body, " \t\n\r\f")) == 0 {
		return pv.StartReq{}, nil
	}
	var b startBody
	if err := json.Unmarshal(body, &b); err != nil {
		return pv.StartReq{}, &ports.LcError{Kind: ports.LcBad, Message: fmt.Sprintf("preview body: %v", err)}
	}
	return pv.StartReq{Mode: b.Mode, Port: b.Port, Dir: b.Dir, PID: b.PID}, nil
}

func writeResult(w http.ResponseWriter, out map[string]any, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	apierr.JSON(w, http.StatusOK, out)
}

func serveGet(w http.ResponseWriter, r *http.Request) {
	if isWindows {
		writeErr(w, windowsUnsupported("preview scan"))
		return
	}
	a := wired(w)
	if a == nil {
		return
	}
	out, err := a.Service.Get(r.Context(), r.PathValue("id"))
	writeResult(w, out, err)
}

func serveStart(w http.ResponseWriter, r *http.Request) {
	if isWindows {
		writeErr(w, windowsUnsupported("preview start"))
		return
	}
	a := wired(w)
	if a == nil {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxStartBody))
	if err != nil {
		writeErr(w, &ports.LcError{Kind: ports.LcBad, Message: fmt.Sprintf("preview body: %v", err)})
		return
	}
	req, err := ParseStartReq(body)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	defer cancel()
	out, err := a.Service.Start(ctx, r.PathValue("id"), req)
	writeResult(w, out, err)
}

func serveStop(w http.ResponseWriter, r *http.Request) {
	if isWindows {
		writeErr(w, windowsUnsupported("preview stop"))
		return
	}
	a := wired(w)
	if a == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
	defer cancel()
	out, err := a.Service.Stop(ctx, r.PathValue("id"))
	writeResult(w, out, err)
}
