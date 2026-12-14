package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ctxcut"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const (
	defaultCallTimeout = 15 * time.Second
	snippetChars       = 200
)

var supportedProtocols = []uint32{20, 22}

func ProtocolSupported(protocol uint32) bool {
	for _, p := range supportedProtocols {
		if p == protocol {
			return true
		}
	}
	return false
}

type Pong struct {
	Version  string `json:"version"`
	Protocol uint32 `json:"protocol"`
}

func (p *Pong) UnmarshalJSON(b []byte) error {
	if err := requireFields(b, "pong", "version", "protocol"); err != nil {
		return err
	}
	type plain Pong
	var v plain
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*p = Pong(v)
	return nil
}

type HerdrError struct {
	Code    string
	Message string
}

func (e *HerdrError) Error() string {
	return fmt.Sprintf("herdr error %s: %s", e.Code, e.Message)
}

type HerdrUnreachable struct {
	Socket string
	Err    error
}

func (e *HerdrUnreachable) Error() string {
	return "connect herdr socket " + e.Socket
}

func (e *HerdrUnreachable) Unwrap() error {
	return e.Err
}

type PartialPaste struct {
	SentBytes int
	Err       error
}

func (e *PartialPaste) Error() string {
	return fmt.Sprintf("partial paste: %d bytes already reached the pane", e.SentBytes)
}

func (e *PartialPaste) Unwrap() error {
	return e.Err
}

func NeverApplied(err error) bool {
	var paste *PartialPaste
	if errors.As(err, &paste) {
		return false
	}
	var herdrErr *HerdrError
	var unreachable *HerdrUnreachable
	return errors.As(err, &herdrErr) || errors.As(err, &unreachable)
}

type rawError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type rawResponse struct {
	ID     *string         `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *rawError       `json:"error"`
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

func checkResponse(resp rawResponse, expected, method string) error {
	if resp.ID == nil || *resp.ID != expected {
		got := "<missing>"
		if resp.ID != nil {
			got = *resp.ID
		}
		return fmt.Errorf("herdr %s response id mismatch: expected %s, got %s", method, expected, got)
	}
	if present(resp.Result) == (resp.Error != nil) {
		return fmt.Errorf("herdr %s response has invalid response envelope: expected exactly one of result/error", method)
	}
	return nil
}

func Snippet(method, body string) string {
	body = strings.TrimSpace(body)
	if method == "pane.read" || method == "agent.read" {
		return fmt.Sprintf("<%d 位元組的畫面內容，不記錄>", len(body))
	}
	runes := []rune(body)
	if len(runes) > snippetChars {
		return string(runes[:snippetChars]) + "…"
	}
	return body
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

func isNotFound(err error) bool {
	var herdrErr *HerdrError
	if !errors.As(err, &herdrErr) {
		return false
	}
	return strings.Contains(herdrErr.Code, "not_found") || herdrErr.Code == "unknown_target" || herdrErr.Code == "invalid_target"
}

func timedOut(method string, timeout time.Duration) error {
	return fmt.Errorf("herdr rpc %s timed out after %s", method, timeout)
}

type Client struct {
	socket    string
	handshake time.Duration
	seq       atomic.Uint64

	mu       sync.Mutex
	lastPong *Pong

	cfgMu         sync.Mutex
	relay         *Relay
	observeBin    string
	observeRemote *RemoteObserve
}

func NewClient(socket string) *Client {
	return &Client{socket: socket, handshake: SubscribeHandshakeTimeout}
}

func SessionSocket(home, session string) string {
	if session == "default" {
		return filepath.Join(home, ".config", "herdr", "herdr.sock")
	}
	return filepath.Join(home, ".config", "herdr", "sessions", session, "herdr.sock")
}

func (c *Client) Socket() string {
	return c.socket
}

func (c *Client) nextID() string {
	return fmt.Sprintf("am-%d", c.seq.Add(1)-1)
}

func (c *Client) Call(method string, params any) (json.RawMessage, error) {
	return c.CallTimeout(method, params, defaultCallTimeout)
}

func (c *Client) CallTimeout(method string, params any, timeout time.Duration) (json.RawMessage, error) {
	return c.callContext(context.Background(), method, params, timeout)
}

func (c *Client) callContext(ctx context.Context, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	if err := ctxcut.Err(ctx); err != nil {
		return nil, err
	}
	id := c.nextID()
	line, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	buf, err := c.exchangeRouted(ctx, append(line, '\n'), id, method, params, timeout, deadline)
	if err != nil {
		return nil, err
	}
	var resp rawResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(buf)), &resp); err != nil {
		return nil, fmt.Errorf("parse herdr response for %s: %s: %w", method, Snippet(method, buf), err)
	}
	if err := checkResponse(resp, id, method); err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, &HerdrError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	return resp.Result, nil
}

func (c *Client) exchangeRouted(ctx context.Context, line []byte, id, method string, params any, timeout time.Duration, deadline time.Time) (string, error) {
	c.cfgMu.Lock()
	relay := c.relay
	c.cfgMu.Unlock()
	if relay != nil && IsShortCall(method, params) {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return "", timedOut(method, timeout)
		}
		got := relay.Exchange(ctx, string(line), id, remaining)
		if got.TimedOut {
			return "", timedOut(method, timeout)
		}
		if got.Sent {
			return got.Line, got.Err
		}
	}
	return c.exchange(ctx, line, method, timeout, deadline)
}

func (c *Client) exchange(ctx context.Context, line []byte, method string, timeout time.Duration, deadline time.Time) (string, error) {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return "", timedOut(method, timeout)
	}
	conn, err := (&net.Dialer{Timeout: remaining}).DialContext(ctx, "unix", c.socket)
	if err != nil {
		if isTimeout(err) {
			return "", timedOut(method, timeout)
		}
		return "", &HerdrUnreachable{Socket: c.socket, Err: err}
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		return "", err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	if _, err := conn.Write(line); err != nil {
		return "", ctxOr(ctx, mapTimeout(err, method, timeout))
	}
	buf, err := readLine(bufio.NewReader(conn))
	if err != nil && !(errors.Is(err, io.EOF) && buf != "") {
		if errors.Is(err, io.EOF) {
			return "", fmt.Errorf("herdr closed connection without a response (%s)", method)
		}
		return "", ctxOr(ctx, mapTimeout(err, method, timeout))
	}
	return buf, nil
}

func ctxOr(ctx context.Context, err error) error {
	if cerr := ctxcut.Err(ctx); cerr != nil {
		return cerr
	}
	return err
}

func mapTimeout(err error, method string, timeout time.Duration) error {
	if isTimeout(err) {
		return timedOut(method, timeout)
	}
	return err
}

func (c *Client) callAs(method string, params any, field string, out any) error {
	return c.callAsContext(context.Background(), method, params, field, out)
}

func (c *Client) callAsContext(ctx context.Context, method string, params any, field string, out any) error {
	v, err := c.callContext(ctx, method, params, defaultCallTimeout)
	if err != nil {
		return err
	}
	return decodeField(v, field, method, out)
}

func decodeField(v json.RawMessage, field, method string, out any) error {
	inner, err := objectField(v, field, method)
	if err != nil {
		return err
	}
	return json.Unmarshal(inner, out)
}

func objectField(v json.RawMessage, field, method string) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(v, &m); err != nil {
		return nil, err
	}
	inner, ok := m[field]
	if !ok || !present(inner) {
		return nil, fmt.Errorf("missing `%s` in %s result: %s", field, method, v)
	}
	return inner, nil
}

func fieldOr(v json.RawMessage, field string) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(v, &m) != nil {
		return v
	}
	if inner, ok := m[field]; ok {
		return inner
	}
	return v
}

func (c *Client) Ping() (Pong, error) {
	return c.PingContext(context.Background())
}

func (c *Client) PingContext(ctx context.Context) (Pong, error) {
	var p Pong
	v, err := c.callContext(ctx, "ping", map[string]any{}, defaultCallTimeout)
	if err == nil {
		err = json.Unmarshal(v, &p)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cerr := ctxcut.Err(ctx); cerr != nil {
		return Pong{}, cerr
	}
	if err != nil {
		c.lastPong = nil
		return Pong{}, err
	}
	c.lastPong = &p
	return p, nil
}

func (c *Client) LastPong() (Pong, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastPong == nil {
		return Pong{}, false
	}
	return *c.lastPong, true
}

type RemoteObserve struct {
	SSHOpts    []string
	Target     string
	RemoteSock string
	PathPrefix string
}

func (c *Client) SetRelay(r *Relay) {
	c.cfgMu.Lock()
	old := c.relay
	c.relay = r
	c.cfgMu.Unlock()
	if old != nil && old != r {
		go func() {
			defer gosafe.Recover("herdr.Client.SetRelay")
			old.Close()
		}()
	}
}

func (c *Client) SetObserveProgram(program string) {
	c.cfgMu.Lock()
	defer c.cfgMu.Unlock()
	c.observeBin = program
}

func (c *Client) SetObserveRemote(r *RemoteObserve) {
	c.cfgMu.Lock()
	defer c.cfgMu.Unlock()
	c.observeRemote = r
}

func (c *Client) ObserveCmd(pane string, cols, rows uint32) ObserveCmd {
	c.cfgMu.Lock()
	remote, program := c.observeRemote, c.observeBin
	c.cfgMu.Unlock()
	if remote != nil {
		script := RemoteScript(remote.PathPrefix, remote.RemoteSock, pane, cols, rows)
		return RemoteObserveCmd(remote.SSHOpts, remote.Target, script)
	}
	if program == "" {
		program = "herdr"
	}
	return LocalObserveCmd(program, c.socket, pane, cols, rows)
}
