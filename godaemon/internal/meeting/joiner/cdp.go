package joiner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const cdpWrite = 5 * time.Second

var errBrowserGone = errors.New("the browser connection is closed")

type cdpReply struct {
	Result json.RawMessage
	Failed bool
}

type cdp struct {
	conn    *websocket.Conn
	onEvent func(session, method string, params json.RawMessage)
	done    chan struct{}

	mu   sync.Mutex
	next int64
	wait map[int64]chan cdpReply
}

func dialCDP(ctx context.Context, url string, onEvent func(session, method string, params json.RawMessage)) (*cdp, error) {
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		return nil, errBrowserGone
	}
	conn.SetReadLimit(16 << 20)
	c := &cdp{conn: conn, onEvent: onEvent, done: make(chan struct{}), wait: map[int64]chan cdpReply{}}
	go func() {
		defer gosafe.Recover("meeting browser reader")
		defer close(c.done)
		defer conn.CloseNow()
		c.read()
	}()
	return c, nil
}

func (c *cdp) read() {
	for {
		_, raw, err := c.conn.Read(context.Background())
		if err != nil {
			return
		}
		var m struct {
			ID        int64           `json:"id"`
			Method    string          `json:"method"`
			SessionID string          `json:"sessionId"`
			Params    json.RawMessage `json:"params"`
			Result    json.RawMessage `json:"result"`
			Error     json.RawMessage `json:"error"`
		}
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		if m.ID == 0 {
			c.onEvent(m.SessionID, m.Method, m.Params)
			continue
		}
		c.mu.Lock()
		ch := c.wait[m.ID]
		delete(c.wait, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- cdpReply{Result: m.Result, Failed: len(m.Error) > 0}
		}
	}
}

func (c *cdp) post(session, method string, params any) (int64, chan cdpReply, error) {
	ch := make(chan cdpReply, 1)
	c.mu.Lock()
	c.next++
	id := c.next
	c.wait[id] = ch
	c.mu.Unlock()
	raw, err := json.Marshal(struct {
		ID        int64  `json:"id"`
		Method    string `json:"method"`
		SessionID string `json:"sessionId,omitempty"`
		Params    any    `json:"params,omitempty"`
	}{id, method, session, params})
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), cdpWrite)
		defer cancel()
		err = c.conn.Write(ctx, websocket.MessageText, raw)
	}
	if err != nil {
		c.forget(id)
		return 0, nil, errBrowserGone
	}
	return id, ch, nil
}

func (c *cdp) forget(id int64) {
	c.mu.Lock()
	delete(c.wait, id)
	c.mu.Unlock()
}

func (c *cdp) await(ctx context.Context, method string, id int64, ch chan cdpReply, out any) error {
	select {
	case r := <-ch:
		if r.Failed {
			return fmt.Errorf("the browser refused %s", method)
		}
		if out == nil {
			return nil
		}
		if json.Unmarshal(r.Result, out) != nil {
			return fmt.Errorf("the browser's answer to %s is not readable", method)
		}
		return nil
	case <-c.done:
		return errBrowserGone
	case <-ctx.Done():
		c.forget(id)
		return fmt.Errorf("the browser did not answer %s: %w", method, ctx.Err())
	}
}

func (c *cdp) call(ctx context.Context, session, method string, params, out any) error {
	id, ch, err := c.post(session, method, params)
	if err != nil {
		return err
	}
	return c.await(ctx, method, id, ch, out)
}

type evalParams struct {
	Expression    string `json:"expression"`
	AwaitPromise  bool   `json:"awaitPromise"`
	ReturnByValue bool   `json:"returnByValue"`
	UserGesture   bool   `json:"userGesture"`
}

func evalOf(js string) evalParams {
	return evalParams{Expression: js, AwaitPromise: true, ReturnByValue: true, UserGesture: true}
}

type evalResult struct {
	Result struct {
		Value json.RawMessage `json:"value"`
	} `json:"result"`
	Exception json.RawMessage `json:"exceptionDetails"`
}

func (r evalResult) into(out any) error {
	if len(r.Exception) > 0 {
		return errors.New("the page script failed")
	}
	if out == nil {
		return nil
	}
	if json.Unmarshal(r.Result.Value, out) != nil {
		return errors.New("the page script gave no usable value")
	}
	return nil
}

func (c *cdp) eval(ctx context.Context, session, js string, out any) error {
	var r evalResult
	if err := c.call(ctx, session, "Runtime.evaluate", evalOf(js), &r); err != nil {
		return err
	}
	return r.into(out)
}
