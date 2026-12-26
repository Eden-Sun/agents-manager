//go:build unix

package remotelab

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

type Call struct {
	Method string
	Params map[string]any
}

type Handler func(params map[string]any) (result any, code, message string)

type FakeHerdr struct {
	t    *testing.T
	path string

	mu       sync.Mutex
	ln       net.Listener
	handlers map[string]Handler
	calls    []Call
	subs     []net.Conn
}

func NewFakeHerdr(t *testing.T, path string) *FakeHerdr {
	t.Helper()
	h := &FakeHerdr{t: t, path: path, handlers: map[string]Handler{}}
	h.Handle("ping", func(map[string]any) (any, string, string) {
		return map[string]any{"version": "0.8.2", "protocol": 22}, "", ""
	})
	h.Listen()
	t.Cleanup(h.Close)
	return h
}

func (h *FakeHerdr) Handle(method string, fn Handler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handlers[method] = fn
}

func (h *FakeHerdr) Calls(method string) []Call {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []Call
	for _, c := range h.calls {
		if method == "" || c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (h *FakeHerdr) Listen() {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ln != nil {
		return
	}
	_ = os.Remove(h.path)
	ln, err := net.Listen("unix", h.path)
	if err != nil {
		h.t.Fatal(err)
	}
	h.ln = ln
	go func() {
		defer gosafe.Recover("remotelab.FakeHerdr.Listen")
		h.accept(ln)
	}()
}

func (h *FakeHerdr) Close() {
	h.mu.Lock()
	ln, subs := h.ln, h.subs
	h.ln, h.subs = nil, nil
	h.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range subs {
		_ = c.Close()
	}
	_ = os.Remove(h.path)
}

func (h *FakeHerdr) accept(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer gosafe.Recover("remotelab.FakeHerdr.accept")
			h.serve(conn)
		}()
	}
}

func (h *FakeHerdr) serve(conn net.Conn) {
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return
	}
	var req struct {
		ID     string         `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if json.Unmarshal([]byte(line), &req) != nil {
		_ = conn.Close()
		return
	}
	h.mu.Lock()
	h.calls = append(h.calls, Call{Method: req.Method, Params: req.Params})
	fn := h.handlers[req.Method]
	h.mu.Unlock()
	if req.Method == "events.subscribe" {
		h.mu.Lock()
		h.subs = append(h.subs, conn)
		h.mu.Unlock()
		reply(conn, map[string]any{"id": req.ID, "result": map[string]any{"subscribed": true}})
		return
	}
	defer conn.Close()
	if fn == nil {
		reply(conn, map[string]any{"id": req.ID, "error": map[string]string{"code": "unknown_method", "message": req.Method}})
		return
	}
	if env, sent := req.Params["env"]; sent && env == nil {
		reply(conn, map[string]any{"id": req.ID, "error": map[string]string{"code": "invalid_request", "message": "invalid type: null, expected a map"}})
		return
	}
	result, code, msg := fn(req.Params)
	if code != "" {
		reply(conn, map[string]any{"id": req.ID, "error": map[string]string{"code": code, "message": msg}})
		return
	}
	reply(conn, map[string]any{"id": req.ID, "result": result})
}

func (h *FakeHerdr) Emit(event string, data any) {
	h.mu.Lock()
	subs := append([]net.Conn(nil), h.subs...)
	h.mu.Unlock()
	for _, c := range subs {
		reply(c, map[string]any{"event": event, "data": data})
	}
}

func reply(conn net.Conn, v any) {
	b, _ := json.Marshal(v)
	_, _ = conn.Write(append(b, '\n'))
}
