package voicecall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	audioDir      = "voice-call"
	alsaFile      = "asound.conf"
	ownerFile     = "owner.json"
	socketFile    = "native"
	cookieFile    = "cookie"
	alsaBase      = "/usr/share/alsa/alsa.conf"
	pulseUpWait   = 5 * time.Second
	pulseDownWait = 2 * time.Second
)

var alsaPluginGlobs = []string{"/usr/lib/*/alsa-lib/libasound_module_pcm_pulse.so", "/usr/lib/alsa-lib/libasound_module_pcm_pulse.so"}

func Dir(dataDir string) string { return filepath.Join(dataDir, audioDir) }

func UsesCallAudio(env map[string]string) bool {
	return strings.HasSuffix(env["ALSA_CONFIG_PATH"], "/"+audioDir+"/"+alsaFile)
}

type Pulse struct {
	Dir     string
	Env     []string
	Args    []string
	Plugin  string
	LookBin func(name string) (string, error)

	mu     sync.Mutex
	opened bool
}

func NewPulse(dataDir string) *Pulse { return &Pulse{Dir: Dir(dataDir), LookBin: exec.LookPath} }

type ownerRecord struct {
	Owner
	PID     int    `json:"pid"`
	Start   string `json:"start"`
	Cmdline string `json:"cmdline"`
}

func (p *Pulse) path(name string) string { return filepath.Join(p.Dir, name) }

func (p *Pulse) Prepare() error {
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(p.Dir, 0o700); err != nil {
		return err
	}
	plugin := ""
	if p.Plugin != "" {
		plugin = fmt.Sprintf("pcm_type.pulse { lib %q }\n", p.Plugin)
	}
	server := "unix:" + p.path(socketFile)
	conf := fmt.Sprintf(`<%s>
%spcm.amcallmic { type pulse server %q device "mic.monitor" }
pcm.amcallspk { type pulse server %q device "spk" }
pcm.!default { type asym playback.pcm "amcallspk" capture.pcm "amcallmic" }
`, alsaBase, plugin, server, server)
	if old, err := os.ReadFile(p.path(alsaFile)); err == nil && string(old) == conf {
		return nil
	}
	return os.WriteFile(p.path(alsaFile), []byte(conf), 0o600)
}

func (p *Pulse) installed() bool {
	for _, bin := range []string{"pulseaudio", "pacat", "pactl"} {
		if _, err := p.LookBin(bin); err != nil {
			return false
		}
	}
	if p.Plugin != "" {
		return true
	}
	for _, g := range alsaPluginGlobs {
		if m, _ := filepath.Glob(g); len(m) > 0 {
			return true
		}
	}
	return false
}

func (p *Pulse) command(ctx context.Context, bin string, args ...string) (*exec.Cmd, error) {
	path, err := p.LookBin(bin)
	if err != nil {
		return nil, ErrAudioMissing
	}
	cmd := exec.CommandContext(ctx, path, args...)
	home := p.path("home")
	cmd.Dir = p.Dir
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "LANG=C", "HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_RUNTIME_DIR=" + p.Dir,
		"PULSE_RUNTIME_PATH=" + p.Dir, "PULSE_STATE_PATH=" + p.Dir, "PULSE_COOKIE=" + p.path(cookieFile),
		"PULSE_SERVER=unix:" + p.path(socketFile), "DBUS_SESSION_BUS_ADDRESS=disabled:",
	}, p.Env...)
	return cmd, nil
}

func (p *Pulse) Open(ctx context.Context, owner Owner) (Device, error) {
	if !p.installed() {
		return nil, ErrAudioMissing
	}
	if err := p.Prepare(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(p.path("home"), 0o700); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opened = true
	if _, err := p.cleanup(ctx); err != nil {
		return nil, err
	}
	d := &pulseDevice{p: p, done: make(chan struct{})}
	sink := " rate=48000 channels=1 format=s16le norewinds=1"
	args := append([]string{"-n", "--daemonize=no", "--use-pid-file=no", "--exit-idle-time=-1", "--disable-shm=yes",
		"--realtime=no", "--high-priority=no", "--log-target=stderr", "--log-level=error"}, p.Args...)
	args = append(args,
		"-L", "module-native-protocol-unix auth-anonymous=1 socket="+p.path(socketFile),
		"-L", "module-null-sink sink_name=mic"+sink, "-L", "module-null-sink sink_name=spk"+sink)
	server, err := p.command(context.Background(), "pulseaudio", args...)
	if err != nil {
		return nil, err
	}
	var said tail
	server.Stderr = &said
	if err := server.Start(); err != nil {
		return nil, err
	}
	d.watch(server)
	if err := p.record(owner, server.Process.Pid); err != nil {
		d.Close()
		return nil, err
	}
	if err := p.waitUp(ctx, d); err != nil {
		d.Close()
		return nil, fmt.Errorf("%w: %s", err, said.String())
	}
	if err := d.streams(); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func (p *Pulse) waitUp(ctx context.Context, d *pulseDevice) error {
	ctx, cancel := context.WithTimeout(ctx, pulseUpWait)
	defer cancel()
	for ctx.Err() == nil {
		select {
		case <-d.done:
			return errors.New("pulseaudio stopped while starting")
		default:
		}
		if conn, err := net.Dial("unix", p.path(socketFile)); err == nil {
			_ = conn.Close()
			if out, err := p.list(ctx, "sinks"); err == nil && len(out) == 2 {
				return nil
			}
		}
		sleep(ctx, 50*time.Millisecond)
	}
	return errors.New("pulseaudio did not come up")
}

func (p *Pulse) list(ctx context.Context, what string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, pulseDownWait)
	defer cancel()
	cmd, err := p.command(ctx, "pactl", "list", "short", what)
	if err != nil {
		return nil, err
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return screenLines(string(out)), nil
}

func (p *Pulse) record(owner Owner, pid int) error {
	start, line, ok := newProcFacts(pid)
	if !ok {
		return errors.New("cannot read the audio server's process facts")
	}
	raw, err := json.Marshal(ownerRecord{Owner: owner, PID: pid, Start: start, Cmdline: line})
	if err != nil {
		return err
	}
	return os.WriteFile(p.path(ownerFile), raw, 0o600)
}

func (p *Pulse) CleanupLeftover(ctx context.Context) (*Owner, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.opened {
		return nil, nil
	}
	return p.cleanup(ctx)
}

func (p *Pulse) cleanup(ctx context.Context) (*Owner, error) {
	raw, err := os.ReadFile(p.path(ownerFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, p.dropSocket()
	}
	if err != nil {
		return nil, err
	}
	var rec ownerRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		slog.Warn("voice call: the leftover audio record is unreadable; nothing was stopped", "error", err)
		rec = ownerRecord{}
	}
	if err := stopLeftover(ctx, rec); err != nil {
		return nil, err
	}
	if err := os.Remove(p.path(ownerFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if rec.BotID == "" {
		return nil, p.dropSocket()
	}
	return &rec.Owner, p.dropSocket()
}

func (p *Pulse) dropSocket() error {
	if err := os.Remove(p.path(socketFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (r ownerRecord) alive() bool {
	if r.PID <= 1 || r.Start == "" || r.Cmdline == "" {
		return false
	}
	start, line, ok := procFacts(r.PID)
	return ok && start == r.Start && line == r.Cmdline
}

func stopLeftover(ctx context.Context, rec ownerRecord) error {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		if !rec.alive() {
			return nil
		}
		proc, err := os.FindProcess(rec.PID)
		if err != nil {
			return err
		}
		if err := proc.Signal(sig); err != nil && rec.alive() {
			return err
		}
		for end := time.Now().Add(pulseDownWait); rec.alive() && time.Now().Before(end) && ctx.Err() == nil; {
			sleep(ctx, 50*time.Millisecond)
		}
	}
	if rec.alive() {
		return errors.New("the previous call's audio server is still running")
	}
	return nil
}

func newProcFacts(pid int) (start, cmdline string, ok bool) {
	for end := time.Now().Add(time.Second); ; {
		if start, cmdline, ok = procFacts(pid); ok || time.Now().After(end) {
			return start, cmdline, ok
		}
		time.Sleep(time.Millisecond)
	}
}

func procFacts(pid int) (start, cmdline string, ok bool) {
	base := filepath.Join("/proc", strconv.Itoa(pid))
	stat, err := os.ReadFile(filepath.Join(base, "stat"))
	if err != nil {
		return "", "", false
	}
	at := bytes.LastIndexByte(stat, ')')
	if at < 0 {
		return "", "", false
	}
	fields := strings.Fields(string(stat[at+1:]))
	line, err := os.ReadFile(filepath.Join(base, "cmdline"))
	if err != nil || len(fields) < 20 || len(line) == 0 {
		return "", "", false
	}
	return fields[19], string(line), true
}

type pulseDevice struct {
	p       *Pulse
	mic     *os.File
	speaker io.ReadCloser

	mu     sync.Mutex
	procs  []*exec.Cmd
	exits  []chan struct{}
	closed bool
	done   chan struct{}
	once   sync.Once
}

func (d *pulseDevice) watch(cmd *exec.Cmd) {
	exit := make(chan struct{})
	d.mu.Lock()
	d.procs, d.exits = append(d.procs, cmd), append(d.exits, exit)
	d.mu.Unlock()
	spawn("voice call audio process", func() {
		_ = cmd.Wait()
		close(exit)
		d.once.Do(func() { close(d.done) })
	})
}

func (d *pulseDevice) streams() error {
	format := []string{"--raw", "--format=s16le", "--rate=" + strconv.Itoa(SampleRate), "--channels=1", "--latency-msec=20", "--process-time-msec=10"}
	play, err := d.p.command(context.Background(), "pacat", append([]string{"-p", "-d", "mic"}, format...)...)
	if err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	shrinkPipe(w)
	play.Stdin = r
	err = play.Start()
	_ = r.Close()
	if err != nil {
		_ = w.Close()
		return err
	}
	d.mic = w
	d.watch(play)
	rec, err := d.p.command(context.Background(), "pacat", append([]string{"-r", "-d", "spk.monitor"}, format...)...)
	if err != nil {
		return err
	}
	or, ow, err := os.Pipe()
	if err != nil {
		return err
	}
	rec.Stdout = ow
	err = rec.Start()
	_ = ow.Close()
	if err != nil {
		_ = or.Close()
		return err
	}
	d.speaker = or
	d.watch(rec)
	return nil
}

func (d *pulseDevice) WriteMic(frame []byte) error {
	_, err := d.mic.Write(frame)
	return err
}

func (d *pulseDevice) ReadSpeaker(frame []byte) error {
	_, err := io.ReadFull(d.speaker, frame)
	return err
}

func (d *pulseDevice) InUse(ctx context.Context) (bool, error) {
	out, err := d.p.list(ctx, "source-outputs")
	return len(out) > 1, err
}

func (d *pulseDevice) Done() <-chan struct{} { return d.done }

func (d *pulseDevice) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	procs, exits := d.procs, d.exits
	d.mu.Unlock()
	for i := len(procs) - 1; i >= 0; i-- {
		_ = procs[i].Process.Signal(syscall.SIGTERM)
		select {
		case <-exits[i]:
		case <-time.After(pulseDownWait):
			_ = procs[i].Process.Kill()
			<-exits[i]
		}
	}
	if d.mic != nil {
		_ = d.mic.Close()
	}
	if d.speaker != nil {
		_ = d.speaker.Close()
	}
	if err := os.Remove(d.p.path(ownerFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("voice call: the audio record could not be removed", "error", err)
	}
	_ = d.p.dropSocket()
}

type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.buf = append(t.buf, b...); len(t.buf) > 2048 {
		t.buf = t.buf[len(t.buf)-2048:]
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}
