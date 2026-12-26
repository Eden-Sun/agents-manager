package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ws"
)

const wsGroup = "ws"

func wirePushSocket(c *core) error {
	d := deps.Current()
	opts := ws.Options{Bus: c.bus, Background: c.state.Background, ShellStream: c.hostSvc.hub, Pages: c.phone}
	if d != nil {
		opts.UIToken = d.UIToken
		opts.Tickets = d.WSTickets
	}
	if c.rt.Mode == ports.ModeLive {
		opts.CheckSession = c.liveSocketCheck(d)
		if c.hosts.external != nil {
			opts.AllowLAN = c.hosts.external.AllowLAN
			opts.ExtraHosts = access.ParseHosts(os.Getenv("AM_ALLOWED_HOSTS"))
			opts.Revoked = c.hosts.external.Lease
		}
	}
	h, err := ws.New(opts)
	if err != nil {
		return err
	}
	c.events.ws = h
	return nil
}

func (c *core) socketOriginOK(host string, origins []string) bool {
	if c.rt.Mode != ports.ModeLive || c.hosts.external == nil {
		return access.OriginOK(host, origins, false, nil)
	}
	return access.OriginOK(host, origins, c.hosts.external.AllowLAN(), access.ParseHosts(os.Getenv("AM_ALLOWED_HOSTS")))
}

func (c *core) liveSocketCheck(d *deps.Deps) func(context.Context) bool {
	if d == nil || d.DataDir == "" || d.DB == nil {
		return func(context.Context) bool { return false }
	}
	path := db.Path(d.DataDir)
	original, err := os.Stat(path)
	if err != nil || !original.Mode().IsRegular() {
		return func(context.Context) bool { return false }
	}
	return func(ctx context.Context) bool {
		if deps.Current() != d || !c.state.Startup.IsReady() {
			return false
		}
		select {
		case <-c.state.Shutdown():
			return false
		default:
		}
		if d.Gate != nil {
			leave, ok := d.Gate.Enter(ctx)
			if !ok {
				return false
			}
			defer leave()
		}
		info, err := os.Stat(path)
		return err == nil && os.SameFile(original, info) && deps.Current() == d
	}
}

var liveWS atomic.Pointer[ws.Handler]

func serveWS(w http.ResponseWriter, r *http.Request) {
	h := liveWS.Load()
	if h == nil {
		deps.Proxy(w, r)
		return
	}
	h.ServeHTTP(w, r)
}

func serveMintTicket(w http.ResponseWriter, r *http.Request) {
	h := liveWS.Load()
	if h == nil {
		deps.Proxy(w, r)
		return
	}
	h.ServeMintTicket(w, r)
}

func init() {
	deps.RouteStream("/ws", wsGroup, http.HandlerFunc(serveWS))
	deps.RouteWrite(http.MethodPost, "/api/ws-tickets", wsGroup, deps.UserOnly, http.HandlerFunc(serveMintTicket))
}

func (c *core) publishWS() {
	liveWS.Store(c.events.ws)
	deps.SetEmitter(&deps.Emitter{Local: func(ctx context.Context, kind string, payload any) error {
		if kind == "bot_read_seen" {
			return c.botReadSeen(ctx, payload)
		}
		return c.bus.Emit(ctx, kind, payload)
	}})
}

func (c *core) botReadSeen(ctx context.Context, payload any) error {
	in, _ := payload.(map[string]any)
	bot, ok := in["bot_id"].(string)
	if !ok {
		return errors.New("bot_read_seen: bad_body")
	}
	if c.misc.push == nil {
		return errors.New("bot_read_seen: web push is not wired")
	}
	c.misc.push.OnBotRead(ctx, bot)
	return nil
}
