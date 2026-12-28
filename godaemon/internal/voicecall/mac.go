package voicecall

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	RefuseMacStart      = "mac_helper_failed"
	RefuseMacOffline    = "mac_host_offline"
	RefuseMacBlackHole  = "mac_blackhole_missing"
	RefuseMacMicrophone = "mac_microphone_denied"
	RefuseMacCapture    = "mac_system_audio_denied"
	RefuseMacOld        = "mac_macos_too_old"
	RefuseMacIntel      = "mac_not_apple_silicon"
	RefuseMacInputBusy  = "mac_input_busy"
	RefuseMacInput      = "mac_input_refused"

	EndMacInput  = "mac_input_changed"
	EndMacDevice = "mac_device_lost"
	EndMacLink   = "mac_link_lost"

	InputOther = "other"
	InputNone  = "none"

	macRecordFile   = "mac-call.json"
	macRecordPrefix = "mac-call-"
	macRecordSuffix = ".json"
	macTokenBytes   = 32
	macCleanup      = 10 * time.Second
	macLockPoll     = 10 * time.Millisecond
	macKillAfter    = 3
	macGiveUp       = 6

	restoreRecording = 3
	restoreRunning   = 4
)

//go:embed machelper/agm-call
var macHelper []byte

var errMacClosed = errors.New("voicecall: the connection to the Mac helper is closed")

func MacHelper() []byte { return macHelper }

type MacTunnel interface {
	Dial(ctx context.Context) (net.Conn, error)
	Mark() string
	Close()
}

type MacHost interface {
	Known(host string) (connected, configured bool)
	Exec(ctx context.Context, host, script string, stdin []byte) (code int, stdout string, err error)
	OpenPane(ctx context.Context, host string) (workspace, pane string, err error)
	Type(ctx context.Context, host, pane, line string) error
	ClosePane(ctx context.Context, host, workspace string) error
	Tunnel(ctx context.Context, host, socket string) (MacTunnel, error)
	BotPane(ctx context.Context, owner Owner) (pane, herdrSocket string, err error)
	EndTunnel(mark string)
	SweepPanes(ctx context.Context, host string) error
}

type MacTiming struct {
	Settle  time.Duration
	Socket  time.Duration
	Reply   time.Duration
	Open    time.Duration
	Silence time.Duration
	Bye     time.Duration
}

func DefaultMacTiming() MacTiming {
	return MacTiming{Settle: 500 * time.Millisecond, Socket: 5 * time.Second, Reply: 10 * time.Second, Open: 15 * time.Second, Silence: 5 * time.Second, Bye: 5 * time.Second}
}

type macSlot struct {
	mu     sync.Mutex
	active bool
	tries  int
}

type Mac struct {
	Dir    string
	Host   MacHost
	Helper []byte
	HangUp func(ctx context.Context, o Owner) bool
	Timing MacTiming

	mu    sync.Mutex
	slots map[string]*macSlot
}

func (m *Mac) slot(host string) *macSlot {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.slots == nil {
		m.slots = make(map[string]*macSlot)
	}
	s := m.slots[host]
	if s == nil {
		s = &macSlot{}
		m.slots[host] = s
	}
	return s
}

type macRecord struct {
	Owner     Owner  `json:"owner"`
	Host      string `json:"host"`
	Helper    string `json:"helper"`
	Dir       string `json:"dir"`
	Workspace string `json:"workspace"`
	Tunnel    string `json:"tunnel,omitempty"`
}

func (m *Mac) sum() string {
	s := sha256.Sum256(m.Helper)
	return hex.EncodeToString(s[:])
}

const macScriptHead = `set -eu
umask 077
d="$HOME/.config/agents-manager/voice-call"
sum() { if command -v shasum >/dev/null 2>&1; then shasum -a 256 "$1"; else sha256sum "$1"; fi | cut -d' ' -f1; }
`

func (m *Mac) lookScript() string {
	return macScriptHead + fmt.Sprintf(`[ "$(uname -s)" = Darwin ] || { echo other; exit 0; }
[ "$(sysctl -n hw.optional.arm64 2>/dev/null)" = 1 ] || { echo intel; exit 0; }
f="$d/bin/agm-call-%s"
[ -x "$f" ] && [ "$(sum "$f")" = %s ] || { echo install; exit 0; }
echo ok
echo "$f"
"$f" check
`, m.sum()[:16], m.sum())
}

func (m *Mac) installScript() string {
	return macScriptHead + fmt.Sprintf(`mkdir -p "$d/bin"
chmod 700 "$d" "$d/bin"
t=$(mktemp "$d/bin/new.XXXXXXXX")
trap 'rm -f "$t"' EXIT
cat > "$t"
[ "$(sum "$t")" = %s ] || exit 9
chmod 700 "$t"
f="$d/bin/agm-call-%s"
mv -f "$t" "$f"
for o in "$d"/bin/agm-call-*; do [ "$o" = "$f" ] || rm -f "$o"; done
`, m.sum(), m.sum()[:16])
}

const macBeginScript = macScriptHead + `for o in "$d"/call.*; do [ -d "$o" ] && rm -rf "$o"; done
c=$(mktemp -d "$d/call.XXXXXXXX")
cat > "$c/token"
echo "$c"
`

func (m *Mac) waitScript(dir string) string {
	return fmt.Sprintf("i=0\nwhile [ $i -lt %d ]; do [ -S %s ] && exit 0; sleep 0.1; i=$((i+1)); done\nexit 1\n",
		max(1, int(m.Timing.Socket/(100*time.Millisecond))), hosts.SHQuote(dir+"/a.sock"))
}

func (m *Mac) refuse(host, step string, err error) *Refusal {
	if up, _ := m.Host.Known(host); !up {
		return &Refusal{Reason: RefuseMacOffline}
	}
	slog.Warn("voice call: the Mac helper could not be used", "host", host, "step", step, "error", err)
	return &Refusal{Reason: RefuseMacStart}
}

func (m *Mac) run(ctx context.Context, host, step, script string, stdin []byte) (string, error) {
	code, out, err := m.Host.Exec(ctx, host, script, stdin)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err == nil && code != 0 {
		err = fmt.Errorf("exit code %d", code)
	}
	if err != nil {
		return "", m.refuse(host, step, err)
	}
	return strings.TrimSpace(out), nil
}

func (m *Mac) look(ctx context.Context, host string) (status, helper string, err error) {
	out, err := m.run(ctx, host, "check", m.lookScript(), nil)
	if err != nil {
		return "", "", err
	}
	lines := strings.SplitN(out, "\n", 3)
	if lines[0] != "ok" {
		return lines[0], "", nil
	}
	var answer macMessage
	if len(lines) != 3 || json.Unmarshal([]byte(lines[2]), &answer) != nil || answer.V != macProtocol {
		return "", "", m.refuse(host, "check", errMacFrame)
	}
	if no := macMissing(answer.Checks, "process_tap", "blackhole"); no != nil {
		return "", "", no
	}
	return "ok", lines[1], nil
}

var macChecks = map[string]string{
	"process_tap": RefuseMacOld, "blackhole": RefuseMacBlackHole, "microphone": RefuseMacMicrophone, "audio_capture": RefuseMacCapture,
}

var macFailures = map[string]string{
	"claude_not_found": RefuseNotRunning, "macos_too_old": RefuseMacOld, "blackhole_missing": RefuseMacBlackHole, "call_running": RefuseEnding,
	"input_busy": RefuseMacInputBusy, "input_refused": RefuseMacInput, "feed_failed": EndAudioFailed,
}

func macMissing(checks map[string]string, names ...string) error {
	for _, n := range names {
		if checks[n] == "missing" {
			return &Refusal{Reason: macChecks[n]}
		}
	}
	return nil
}

func (m *Mac) ensure(ctx context.Context, host string) (string, error) {
	for range 2 {
		status, helper, err := m.look(ctx, host)
		if err != nil {
			return "", err
		}
		switch status {
		case "ok":
			return helper, nil
		case "other":
			return "", &Refusal{Reason: RefuseNotSupported}
		case "intel":
			return "", &Refusal{Reason: RefuseMacIntel}
		}
		if _, err := m.run(ctx, host, "install", m.installScript(), m.Helper); err != nil {
			return "", err
		}
	}
	return "", m.refuse(host, "install", errors.New("the installed helper did not match"))
}

func (m *Mac) Open(ctx context.Context, host string, owner Owner, pid int) (Device, error) {
	if up, _ := m.Host.Known(host); !up {
		return nil, &Refusal{Reason: RefuseMacOffline}
	}
	slot := m.slot(host)
	for !slot.mu.TryLock() {
		if sleep(ctx, macLockPoll); ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	defer slot.mu.Unlock()
	if slot.active || !m.recoverHost(ctx, host, slot) {
		return nil, &Refusal{Reason: RefuseEnding}
	}
	m.sweep(ctx, host)
	helper, err := m.ensure(ctx, host)
	if err != nil {
		return nil, err
	}
	secret := make([]byte, macTokenBytes)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(secret)
	prepare, cancel := context.WithTimeout(context.WithoutCancel(ctx), macCleanup)
	dir, err := m.run(prepare, host, "prepare", macBeginScript, []byte(token))
	cancel()
	if err != nil {
		return nil, err
	}
	rec := &macRecord{Owner: owner, Host: host, Helper: helper, Dir: dir}
	if err := m.record(rec); err != nil {
		return nil, err
	}
	d, sure, err := m.start(ctx, rec, token, pid)
	if err != nil {
		m.settle(rec, sure, slot)
		return nil, err
	}
	slot.active = true
	spawn("voice call Mac helper", d.read)
	return d, nil
}

func (m *Mac) start(ctx context.Context, rec *macRecord, token string, pid int) (dev *macDevice, sure bool, err error) {
	botPane, herdrSocket, err := m.Host.BotPane(ctx, rec.Owner)
	if err != nil {
		return nil, true, m.refuse(rec.Host, "bot pane", err)
	}
	ws, pane, err := m.Host.OpenPane(ctx, rec.Host)
	if err != nil {
		return nil, true, m.refuse(rec.Host, "pane", err)
	}
	rec.Workspace = ws
	if err := m.record(rec); err != nil {
		return nil, true, err
	}
	tunnel, err := m.Host.Tunnel(ctx, rec.Host, rec.Dir+"/a.sock")
	if err != nil {
		return nil, true, m.refuse(rec.Host, "tunnel", err)
	}
	defer func() {
		if err != nil {
			tunnel.Close()
		}
	}()
	rec.Tunnel = tunnel.Mark()
	if err = m.record(rec); err != nil {
		return nil, true, err
	}
	line := "exec " + hosts.SHQuote(rec.Helper) + " serve --dir " + hosts.SHQuote(rec.Dir)
	for try := 0; ; try++ {
		sleep(ctx, m.Timing.Settle)
		if err = m.Host.Type(ctx, rec.Host, pane, line); err != nil && try == 0 {
			return nil, true, m.refuse(rec.Host, "start", err)
		}
		if _, err = m.run(ctx, rec.Host, "start", m.waitScript(rec.Dir), nil); err == nil {
			break
		}
		if try > 0 || ctx.Err() != nil {
			return nil, true, err
		}
	}
	conn, err := tunnel.Dial(ctx)
	if err != nil {
		return nil, true, m.refuse(rec.Host, "connect", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer func() {
		if err != nil {
			_ = conn.Close()
		}
	}()
	w := &macWire{conn: conn}
	if err = w.control(macHello{Type: "hello", V: macProtocol, Token: token, PID: pid}); err != nil {
		return nil, true, m.refuse(rec.Host, "hello", err)
	}
	ready, err := m.answer(w, rec.Host, "ready", m.Timing.Reply)
	if err != nil {
		return nil, true, err
	}
	if ready.V != macProtocol {
		return nil, true, m.refuse(rec.Host, "ready", errMacFrame)
	}
	if err = macMissing(ready.Checks, "process_tap", "blackhole", "microphone", "audio_capture"); err != nil {
		return nil, true, err
	}
	if err = w.control(macOpen{Type: "open", Pane: botPane, Socket: herdrSocket}); err != nil {
		return nil, false, m.refuse(rec.Host, "open", err)
	}
	if _, err = m.answer(w, rec.Host, "opened", m.Timing.Open); err != nil {
		var no *macFailed
		if errors.As(err, &no) {
			return nil, true, no.Refusal
		}
		return nil, false, err
	}
	return &macDevice{m: m, w: w, rec: rec, tunnel: tunnel, in: newRing(), done: make(chan struct{}), stuck: make(chan struct{})}, true, nil
}

type macFailed struct{ *Refusal }

func (e *macFailed) Unwrap() error { return e.Refusal }

func (m *Mac) answer(w *macWire, host, want string, wait time.Duration) (macMessage, error) {
	deadline := time.Now().Add(wait)
	for {
		_, msg, err := w.read(time.Until(deadline))
		switch {
		case err != nil:
			return msg, m.refuse(host, want, err)
		case msg.Type == want:
			return msg, nil
		case msg.Type == "failed":
			reason := macFailures[msg.Code]
			if reason == "" {
				reason = RefuseMacStart
			}
			slog.Warn("voice call: the Mac helper refused the call", "host", host, "reason", reason)
			return msg, &macFailed{&Refusal{Reason: reason}}
		}
	}
}

func (m *Mac) legacyPath() string { return filepath.Join(m.Dir, macRecordFile) }

func (m *Mac) recordPath(host string) string {
	return filepath.Join(m.Dir, macRecordPrefix+hostKey(host)+macRecordSuffix)
}

func (m *Mac) record(rec *macRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return err
	}
	dst := m.recordPath(rec.Host)
	tmp := dst + ".new"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func (m *Mac) forgetFile(path string, slot *macSlot) bool {
	if slot != nil {
		slot.tries = 0
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("voice call: the record of the call on the Mac could not be removed", "error", err)
		return false
	}
	return true
}

func (m *Mac) finish(rec *macRecord, clean bool) {
	slot := m.slot(rec.Host)
	slot.mu.Lock()
	defer slot.mu.Unlock()
	slot.active = false
	m.settle(rec, clean, slot)
}

func (m *Mac) settle(rec *macRecord, clean bool, slot *macSlot) {
	if !clean {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), macCleanup)
	defer cancel()
	if err := m.clear(ctx, rec); err != nil {
		slog.Warn("voice call: the call's files on the Mac are still there; removed later", "host", rec.Host, "error", err)
		return
	}
	m.forgetFile(m.recordPath(rec.Host), slot)
}

func (m *Mac) sweep(ctx context.Context, host string) {
	if err := m.Host.SweepPanes(ctx, host); err != nil {
		slog.Warn("voice call: leftover helper panes on the Mac could not be looked for", "host", host, "error", err)
	}
}

func (m *Mac) clear(ctx context.Context, rec *macRecord) error {
	if rec.Tunnel != "" {
		m.Host.EndTunnel(rec.Tunnel)
	}
	if rec.Workspace != "" {
		if err := m.Host.ClosePane(ctx, rec.Host, rec.Workspace); err != nil {
			return err
		}
	}
	m.sweep(ctx, rec.Host)
	if filepath.Base(filepath.Dir(rec.Dir)) != audioDir || !strings.HasPrefix(filepath.Base(rec.Dir), "call.") {
		return nil
	}
	code, _, err := m.Host.Exec(ctx, rec.Host, "rm -rf "+hosts.SHQuote(rec.Dir), nil)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit code %d", code)
	}
	return err
}

func (m *Mac) recordFiles() []string {
	var paths []string
	if _, err := os.Stat(m.legacyPath()); err == nil {
		paths = append(paths, m.legacyPath())
	}
	entries, err := os.ReadDir(m.Dir)
	if err != nil {
		return paths
	}
	for _, ent := range entries {
		name := ent.Name()
		if !ent.IsDir() && strings.HasPrefix(name, macRecordPrefix) && strings.HasSuffix(name, macRecordSuffix) {
			paths = append(paths, filepath.Join(m.Dir, name))
		}
	}
	return paths
}

func (m *Mac) Recover(ctx context.Context) (settled bool) {
	paths := m.recordFiles()
	if len(paths) == 0 {
		return true
	}
	all := true
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var rec macRecord
		if err == nil {
			err = json.Unmarshal(raw, &rec)
		}
		if err != nil || rec.Host == "" {
			slog.Warn("voice call: the record of the call on the Mac is unreadable", "error", err)
			if !m.forgetFile(path, nil) {
				all = false
			}
			continue
		}
		slot := m.slot(rec.Host)
		if !slot.mu.TryLock() {
			all = false
			continue
		}
		ok := slot.active || m.recoverRecord(ctx, path, rec, slot)
		slot.mu.Unlock()
		if !ok {
			all = false
		}
	}
	return all
}

func (m *Mac) recoverHost(ctx context.Context, host string, slot *macSlot) bool {
	if !m.recoverFile(ctx, m.recordPath(host), slot) {
		return false
	}
	raw, err := os.ReadFile(m.legacyPath())
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	var rec macRecord
	if err == nil {
		err = json.Unmarshal(raw, &rec)
	}
	if err != nil || rec.Host == "" {
		slog.Warn("voice call: the record of the call on the Mac is unreadable", "error", err)
		return m.forgetFile(m.legacyPath(), slot)
	}
	if rec.Host != host {
		return true
	}
	return m.recoverRecord(ctx, m.legacyPath(), rec, slot)
}

func (m *Mac) recoverFile(ctx context.Context, path string, slot *macSlot) bool {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	var rec macRecord
	if err == nil {
		err = json.Unmarshal(raw, &rec)
	}
	if err != nil || rec.Host == "" {
		slog.Warn("voice call: the record of the call on the Mac is unreadable", "error", err)
		return m.forgetFile(path, slot)
	}
	return m.recoverRecord(ctx, path, rec, slot)
}

func (m *Mac) recoverRecord(ctx context.Context, path string, rec macRecord, slot *macSlot) bool {
	if rec.Tunnel != "" {
		m.Host.EndTunnel(rec.Tunnel)
	}
	up, configured := m.Host.Known(rec.Host)
	if !configured {
		return m.forgetFile(path, slot)
	}
	if !up || !m.HangUp(ctx, rec.Owner) {
		return false
	}
	helper := hosts.SHQuote(rec.Helper)
	code, _, err := m.Host.Exec(ctx, rec.Host, "[ -x "+helper+" ] || exit 0\nexec "+helper+" restore --wait 2\n", nil)
	if err != nil {
		return false
	}
	if code != 0 {
		slot.tries++
		slog.Warn("voice call: the Mac's microphone setting is not back yet", "host", rec.Host, "exit", code, "try", slot.tries)
		if code == restoreRunning && slot.tries >= macKillAfter && rec.Workspace != "" {
			if err := m.Host.ClosePane(ctx, rec.Host, rec.Workspace); err != nil {
				slog.Warn("voice call: the helper's pane could not be closed", "host", rec.Host, "error", err)
			}
		}
		if code == restoreRecording || code == restoreRunning || slot.tries < macGiveUp {
			return false
		}
	}
	if err := m.clear(ctx, &rec); err != nil {
		slog.Warn("voice call: the call's files on the Mac are still there; removed later", "host", rec.Host, "error", err)
		return false
	}
	return m.forgetFile(path, slot)
}
