package voicecall

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	plugMagic   = 0x414d4731
	plugStart   = 1
	plugStop    = 2
	plugData    = 3
	plugMsg     = 16
	maxQueued   = 9600
	maxPlugs    = 8
	micSendBuf  = 8 << 10
	helloWait   = 2 * time.Second
	acceptRetry = 100 * time.Millisecond
	lateRestart = 200 * time.Millisecond
)

var (
	alsaLibGlobs = []string{"/lib/*/libasound.so.2", "/usr/lib/*/libasound.so.2", "/usr/lib/libasound.so.2", "/usr/lib64/libasound.so.2"}
	errClosed    = errors.New("voicecall: the call audio is closed")
)

func alsaInstalled() bool {
	if _, err := os.Stat(alsaBase); err != nil {
		return false
	}
	return slices.ContainsFunc(alsaLibGlobs, func(g string) bool { m, _ := filepath.Glob(g); return len(m) > 0 })
}

func (a *ALSA) Ready() bool { return len(alsaPlugin) != 0 && alsaInstalled() }

func (a *ALSA) Open(_ context.Context, owner Owner, pid int) (Device, error) {
	if !a.Ready() {
		return nil, ErrAudioMissing
	}
	if err := a.Prepare(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.opened = true
	if err := a.drop(); err != nil {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: a.path(socketFile), Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := a.record(owner); err != nil {
		_ = l.Close()
		return nil, err
	}
	d := &alsaDevice{a: a, l: l, pid: pid, done: make(chan struct{}), next: time.Now()}
	spawn("voice call audio socket", d.accept)
	return d, nil
}

type plug struct {
	conn    *net.UnixConn
	raw     syscall.RawConn
	ready   bool
	speaker bool
	on      bool
	gen     uint32
	queue   []byte
	owed    uint32
	credit  []byte
}

type alsaDevice struct {
	a    *ALSA
	l    *net.UnixListener
	pid  int
	done chan struct{}
	next time.Time

	mu      sync.Mutex
	plugs   []*plug
	closed  bool
	refused int
}

const (
	refusalsLogged = 5
	maxAncestors   = 16
)

func (d *alsaDevice) accept() {
	for {
		conn, err := d.l.AcceptUnix()
		if errors.Is(err, net.ErrClosed) {
			d.shut()
			return
		}
		if err != nil {
			select {
			case <-d.done:
				return
			case <-time.After(acceptRetry):
			}
			continue
		}
		raw, err := conn.SyscallConn()
		p := &plug{conn: conn, raw: raw}
		if err != nil || !d.called(raw) || !d.add(p) {
			_ = conn.Close()
			continue
		}
		spawn("voice call audio client", func() { d.serve(p) })
	}
}

func (d *alsaDevice) peer() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.pid
}

func (d *alsaDevice) called(raw syscall.RawConn) bool {
	want := d.peer()
	uid, pid, ok := peerOf(raw)
	if ok && uid == os.Geteuid() && within(pid, want) {
		return true
	}
	d.mu.Lock()
	d.refused++
	first := d.refused <= refusalsLogged
	d.mu.Unlock()
	if first {
		slog.Warn("voice call: audio refused, the process is neither the called bot's Claude Code nor started by it", "process", pid, "called", want)
	}
	return false
}

func within(pid, root int) bool {
	if root <= 0 {
		return false
	}
	for range maxAncestors {
		if pid == root {
			return true
		}
		if pid <= 1 {
			return false
		}
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return false
		}
		i := strings.LastIndex(string(stat), ") ")
		if i < 0 {
			return false
		}
		f := strings.Fields(string(stat)[i+2:])
		if len(f) < 2 {
			return false
		}
		if pid, err = strconv.Atoi(f[1]); err != nil {
			return false
		}
	}
	return false
}

func peerOf(raw syscall.RawConn) (uid, pid int, ok bool) {
	var peer *syscall.Ucred
	var err error
	cerr := raw.Control(func(fd uintptr) {
		peer, err = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if cerr != nil || err != nil {
		return 0, 0, false
	}
	return int(peer.Uid), int(peer.Pid), true
}

func peerIs(raw syscall.RawConn, uid, pid int) bool {
	u, p, ok := peerOf(raw)
	return ok && u == uid && pid > 0 && p == pid
}

func (d *alsaDevice) serve(p *plug) {
	conn := p.conn
	defer d.remove(p)
	defer func() { _ = conn.Close() }()
	var head [plugMsg]byte
	_ = conn.SetReadDeadline(time.Now().Add(helloWait))
	if _, err := io.ReadFull(conn, head[:]); err != nil || binary.NativeEndian.Uint32(head[:]) != plugMagic {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	role := binary.NativeEndian.Uint32(head[4:])
	if role > 1 {
		return
	}
	if role == 0 {
		_ = conn.SetWriteBuffer(micSendBuf)
	}
	d.mu.Lock()
	p.ready, p.speaker = true, role == 1
	d.mu.Unlock()
	for {
		if _, err := io.ReadFull(conn, head[:]); err != nil {
			return
		}
		op, gen, size := binary.NativeEndian.Uint32(head[:]), binary.NativeEndian.Uint32(head[4:]), binary.NativeEndian.Uint32(head[8:])
		var data []byte
		if op == plugData {
			if !p.speaker || size > maxQueued || size%2 != 0 {
				return
			}
			data = make([]byte, size)
			if _, err := io.ReadFull(conn, data); err != nil {
				return
			}
		}
		if !d.take(p, op, gen, data) {
			return
		}
	}
}

func (d *alsaDevice) add(p *plug) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || len(d.plugs) >= maxPlugs {
		return false
	}
	d.plugs = append(d.plugs, p)
	return true
}

func (d *alsaDevice) remove(p *plug) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.plugs = slices.DeleteFunc(d.plugs, func(o *plug) bool { return o == p })
}

func (d *alsaDevice) take(p *plug, op, gen uint32, data []byte) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if gen != p.gen {
		p.gen, p.queue, p.owed = gen, nil, 0
	}
	switch op {
	case plugStart:
		p.on = true
	case plugStop:
		p.on, p.queue, p.owed = false, nil, 0
	case plugData:
		if len(p.queue)+len(data) > maxQueued {
			return false
		}
		p.queue = append(p.queue, data...)
	default:
		return false
	}
	return true
}

func (p *plug) send(b []byte) (n int, err error) {
	werr := p.raw.Write(func(fd uintptr) bool {
		n, err = syscall.SendmsgN(int(fd), b, nil, nil, syscall.MSG_DONTWAIT|syscall.MSG_NOSIGNAL)
		return true
	})
	if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
		return 0, nil
	}
	return max(n, 0), errors.Join(werr, err)
}

func (d *alsaDevice) WriteMic(frame []byte) error {
	_, err := d.WriteMicProven(frame)
	return err
}

func (d *alsaDevice) WriteMicProven(frame []byte) (taken bool, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return false, errClosed
	}
	for _, p := range d.plugs {
		if p.speaker || !p.on {
			continue
		}
		if n, err := p.send(frame); err != nil || n != 0 && n != len(frame) {
			_ = p.conn.Close()
		} else if n == len(frame) {
			taken = true
		}
	}
	return taken, nil
}

func (d *alsaDevice) ReadSpeaker(frame []byte) error {
	d.next = d.next.Add(frameTime)
	if late := time.Since(d.next); late > lateRestart {
		d.next = time.Now()
	}
	t := time.NewTimer(time.Until(d.next))
	defer t.Stop()
	select {
	case <-d.done:
		return errClosed
	case <-t.C:
	}
	clear(frame)
	d.mu.Lock()
	defer d.mu.Unlock()
	filled := false
	for _, p := range slices.Backward(d.plugs) {
		if !p.speaker || !p.on {
			continue
		}
		n := min(len(p.queue), len(frame))
		if n > 0 && !filled {
			copy(frame, p.queue[:n])
			filled = true
		}
		p.queue = p.queue[n:]
		p.owed += uint32(n / 2)
		p.pay()
	}
	return nil
}

func (p *plug) pay() {
	if len(p.credit) == 0 && p.owed > 0 {
		p.credit = binary.NativeEndian.AppendUint32(binary.NativeEndian.AppendUint32(nil, p.gen), p.owed)
		p.owed = 0
	}
	if len(p.credit) == 0 {
		return
	}
	n, err := p.send(p.credit)
	if err != nil {
		_ = p.conn.Close()
		n = len(p.credit)
	}
	p.credit = p.credit[n:]
}

func (d *alsaDevice) InUse(context.Context) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.ContainsFunc(d.plugs, func(p *plug) bool { return p.ready && !p.speaker }), nil
}

func (d *alsaDevice) Done() <-chan struct{} { return d.done }

func (d *alsaDevice) shut() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return false
	}
	d.closed = true
	close(d.done)
	for _, p := range d.plugs {
		_ = p.conn.Close()
	}
	return true
}

func (d *alsaDevice) Close() {
	d.shut()
	_ = d.l.Close()
	if err := d.a.drop(); err != nil {
		slog.Warn("voice call: the call's files could not be removed", "error", err)
	}
}
