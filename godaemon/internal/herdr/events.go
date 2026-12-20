package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const SubscribeHandshakeTimeout = 15 * time.Second

const eventBuffer = 256

type Event struct {
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

func (e *Event) UnmarshalJSON(b []byte) error {
	if err := requireFields(b, "event", "event"); err != nil {
		return err
	}
	type plain Event
	var v plain
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if len(v.Data) == 0 {
		v.Data = json.RawMessage("null")
	}
	*e = Event(v)
	return nil
}

type Subscription struct {
	C    <-chan Event
	conn net.Conn
	done chan struct{}
	once sync.Once
}

func (s *Subscription) Close() {
	s.once.Do(func() {
		close(s.done)
		s.conn.Close()
	})
}

func (c *Client) handshakeErr(err error) error {
	if isTimeout(err) {
		return fmt.Errorf("herdr events.subscribe 握手逾時（%s）", c.handshake)
	}
	return err
}

func (c *Client) Subscribe(subscriptions []map[string]any) (*Subscription, error) {
	id := c.nextID()
	line, err := json.Marshal(map[string]any{"id": id, "method": "events.subscribe", "params": map[string]any{"subscriptions": subscriptions}})
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(c.handshake)
	conn, err := dialHerdr(context.Background(), c.socket, deadline)
	if err != nil {
		if isTimeout(err) {
			return nil, c.handshakeErr(err)
		}
		return nil, &HerdrUnreachable{Socket: c.socket, Err: err}
	}
	reader, err := c.subscribeAck(conn, append(line, '\n'), id, deadline)
	if err != nil {
		conn.Close()
		return nil, err
	}
	out := make(chan Event, eventBuffer)
	sub := &Subscription{C: out, conn: conn, done: make(chan struct{})}
	go func() {
		defer gosafe.Recover("herdr.Client.Subscribe")
		sub.pump(reader, out)
	}()
	return sub, nil
}

func (c *Client) subscribeAck(conn net.Conn, line []byte, id string, deadline time.Time) (*bufio.Reader, error) {
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	if _, err := conn.Write(line); err != nil {
		return nil, c.handshakeErr(err)
	}
	reader := bufio.NewReader(conn)
	first, err := readLine(reader)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, c.handshakeErr(err)
	}
	var ack rawResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(first)), &ack); err != nil {
		return nil, fmt.Errorf("parse subscribe ack: %s: %w", Snippet("events.subscribe", first), err)
	}
	if err := checkResponse(ack, id, "events.subscribe"); err != nil {
		return nil, err
	}
	if ack.Error != nil {
		return nil, &HerdrError{Code: ack.Error.Code, Message: ack.Error.Message}
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	return reader, nil
}

func (s *Subscription) pump(reader *bufio.Reader, out chan<- Event) {
	defer close(out)
	defer s.conn.Close()
	for {
		line, err := readLine(reader)
		if t := strings.TrimRightFunc(line, unicode.IsSpace); t != "" {
			if !s.deliver(t, out) {
				return
			}
		}
		if err != nil {
			if errors.Is(err, errLineTooLong) {
				slog.Warn("herdr event stream closed", "error", err)
			}
			return
		}
	}
}

func (s *Subscription) deliver(t string, out chan<- Event) bool {
	var ev Event
	if err := json.Unmarshal([]byte(t), &ev); err == nil {
		select {
		case out <- ev:
			return true
		case <-s.done:
			return false
		}
	}
	var resp rawResponse
	if json.Unmarshal([]byte(t), &resp) == nil && resp.Error != nil {
		return false
	}
	return true
}
