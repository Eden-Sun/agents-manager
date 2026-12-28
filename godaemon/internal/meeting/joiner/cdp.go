package joiner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const (
	cdpWrite = 5 * time.Second
	cdpLimit = 16 << 20
)

var errBrowserGone = errors.New("the browser connection is closed")

type cdpReply struct {
	Result json.RawMessage
	Failed bool
}

type cdp struct {
	in, out *os.File
	onEvent func(session, method string, params json.RawMessage)
	done    chan struct{}
	writing sync.Mutex

	mu   sync.Mutex
	next int64
	wait map[int64]chan cdpReply
}

func newCDP(in, out *os.File, onEvent func(session, method string, params json.RawMessage)) *cdp {
	c := &cdp{in: in, out: out, onEvent: onEvent, done: make(chan struct{}), wait: map[int64]chan cdpReply{}}
	go func() {
		defer gosafe.Recover("meeting browser reader")
		defer close(c.done)
		defer c.close()
		c.read()
	}()
	return c
}

func (c *cdp) close() {
	_ = c.in.Close()
	_ = c.out.Close()
}

func untilNUL(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if i := bytes.IndexByte(data, 0); i >= 0 {
		return i + 1, data[:i], nil
	}
	return 0, nil, nil
}

func (c *cdp) read() {
	messages := bufio.NewScanner(c.out)
	messages.Buffer(nil, cdpLimit)
	messages.Split(untilNUL)
	for messages.Scan() {
		raw := messages.Bytes()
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
		err = c.write(append(raw, 0))
	}
	if err != nil {
		c.forget(id)
		return 0, nil, errBrowserGone
	}
	return id, ch, nil
}

func (c *cdp) write(raw []byte) error {
	c.writing.Lock()
	defer c.writing.Unlock()
	err := c.in.SetWriteDeadline(time.Now().Add(cdpWrite))
	if err == nil {
		_, err = c.in.Write(raw)
	}
	if err != nil {
		c.close()
	}
	return err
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
