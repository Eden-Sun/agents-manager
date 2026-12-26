package voicecall

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

const (
	macProtocol   = 1
	macAudio      = 1
	macControl    = 2
	macHead       = 8
	macMaxControl = 4096
	macWriteWait  = 2 * time.Second
)

var errMacFrame = errors.New("voicecall: the Mac helper sent a frame outside the contract")

type macMessage struct {
	Type      string            `json:"type"`
	V         int               `json:"v"`
	Build     string            `json:"build"`
	Checks    map[string]string `json:"checks"`
	Code      string            `json:"code"`
	Reason    string            `json:"reason"`
	Recording bool              `json:"claude_recording"`
	Stuck     bool              `json:"stuck_recording"`
	Input     string            `json:"input"`
}

type macHello struct {
	Type  string `json:"type"`
	V     int    `json:"v"`
	Token string `json:"token"`
	PID   int    `json:"claude_pid"`
}

type macOpen struct {
	Type   string `json:"type"`
	Pane   string `json:"pane"`
	Socket string `json:"herdr_socket"`
}

type macStop struct {
	Type string `json:"type"`
}

type macWire struct {
	conn net.Conn

	mu  sync.Mutex
	seq uint32
}

func (w *macWire) send(kind byte, body []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	frame := make([]byte, macHead, macHead+len(body))
	frame[0] = kind
	binary.BigEndian.PutUint16(frame[2:], uint16(len(body)))
	binary.BigEndian.PutUint32(frame[4:], w.seq)
	w.seq++
	if err := w.conn.SetWriteDeadline(time.Now().Add(macWriteWait)); err != nil {
		return err
	}
	_, err := w.conn.Write(append(frame, body...))
	return err
}

func (w *macWire) control(m any) error {
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return w.send(macControl, body)
}

func (w *macWire) read(wait time.Duration) (audio []byte, m macMessage, err error) {
	if err := w.conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		return nil, m, err
	}
	var head [macHead]byte
	if _, err := io.ReadFull(w.conn, head[:]); err != nil {
		return nil, m, err
	}
	size := int(binary.BigEndian.Uint16(head[2:]))
	known := head[0] == macAudio && size == FrameBytes || head[0] == macControl && size <= macMaxControl
	if head[1] != 0 || !known {
		return nil, m, errMacFrame
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(w.conn, body); err != nil {
		return nil, m, err
	}
	if head[0] == macAudio {
		return body, m, nil
	}
	if json.Unmarshal(body, &m) != nil || m.Type == "" {
		return nil, m, errMacFrame
	}
	return nil, m, nil
}
