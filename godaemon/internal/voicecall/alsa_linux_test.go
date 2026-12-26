package voicecall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func shortALSA(t *testing.T) *ALSA {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "vc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return NewALSA(dir)
}

func openALSA(t *testing.T, a *ALSA) *alsaDevice {
	t.Helper()
	dev, err := a.Open(context.Background(), Owner{BotID: "b", RunID: "r"}, os.Getpid())
	if errors.Is(err, ErrAudioMissing) {
		t.Skip("libasound is not installed")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dev.Close)
	return dev.(*alsaDevice)
}

func ramp(seconds int) []byte {
	var out []byte
	for i := range seconds * SampleRate {
		out = binary.LittleEndian.AppendUint16(out, uint16((i*37)%20000+1))
	}
	return out
}

func broken(pcm []byte) (sound, breaks int) {
	last := -1
	for i := 0; i+1 < len(pcm); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(pcm[i:])))
		if v == 0 && last < 0 {
			continue
		}
		if last >= 0 && v != (last-1+37)%20000+1 {
			breaks++
		}
		sound, last = sound+1, v
	}
	return sound, breaks
}

func alsaTool(t *testing.T, a *ALSA, tool string, args ...string) *exec.Cmd {
	t.Helper()
	root := os.Getenv("VOICECALL_ALSA_TOOLS")
	bin, err := exec.LookPath(filepath.Join(root, tool))
	if err != nil {
		t.Skip("no " + tool + "; set VOICECALL_ALSA_TOOLS to the folder that has it")
	}
	cmd := exec.Command("sh", append([]string{"-c", `read x <&3; exec "$0" "$@"`, bin, "-q", "-t", "raw", "-f", "S16_LE", "-r", "24000", "-c", "1", "--period-size=600", "--buffer-size=2400"}, args...)...)
	cmd.Env = append(os.Environ(), "ALSA_CONFIG_PATH="+a.path(confFile))
	return cmd
}

func (d *alsaDevice) startAs(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	cmd.ExtraFiles = []*os.File{r}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	if d != nil {
		d.mu.Lock()
		d.pid = cmd.Process.Pid
		d.mu.Unlock()
	}
	if _, err := w.WriteString("go\n"); err != nil {
		t.Fatal(err)
	}
}

func TestTheRealPluginCarriesTheMicrophoneWithoutABreak(t *testing.T) {
	a := shortALSA(t)
	d := openALSA(t, a)
	rec := alsaTool(t, a, "arecord", "-d", "4")
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		silence, tone := make([]byte, FrameBytes), ramp(2)
		tick := time.NewTicker(frameTime)
		defer tick.Stop()
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			f := silence
			if at := (n - 50) * FrameBytes; at >= 0 && at+FrameBytes <= len(tone) {
				f = tone[at : at+FrameBytes]
			}
			if d.WriteMic(f) != nil {
				return
			}
		}
	}()
	if used, _ := d.InUse(context.Background()); used {
		t.Fatal("in use before the bot opens it")
	}
	time.AfterFunc(time.Second, func() {
		if used, _ := d.InUse(context.Background()); !used {
			t.Error("not in use while the bot records")
		}
	})
	var sound bytes.Buffer
	rec.Stdout = &sound
	start := time.Now()
	d.startAs(t, rec)
	if err := rec.Wait(); err != nil {
		t.Fatal(err)
	}
	out := sound.Bytes()
	if took := time.Since(start); math.Abs(took.Seconds()-4) > 0.3 {
		t.Errorf("4 s of sound took %v", took)
	}
	for len(out) >= 2 && out[len(out)-1] == 0 && out[len(out)-2] == 0 {
		out = out[:len(out)-2]
	}
	if sound, breaks := broken(out); sound != 2*SampleRate || breaks != 0 {
		t.Errorf("%d samples, %d breaks", sound, breaks)
	}
}

func TestTheRealPluginCarriesTheVoiceWithoutABreak(t *testing.T) {
	a := shortALSA(t)
	d := openALSA(t, a)
	play := alsaTool(t, a, "aplay")
	in := ramp(2)
	play.Stdin = strings.NewReader(string(in))
	d.startAs(t, play)
	var got []byte
	for start := time.Now(); time.Since(start) < 2500*time.Millisecond; {
		f := make([]byte, FrameBytes)
		if err := d.ReadSpeaker(f); err != nil {
			t.Fatal(err)
		}
		got = append(got, f...)
	}
	if err := play.Wait(); err != nil {
		t.Fatal(err)
	}
	for len(got) >= 2 && got[len(got)-1] == 0 && got[len(got)-2] == 0 {
		got = got[:len(got)-2]
	}
	if sound, breaks := broken(got); sound != len(in)/2 || breaks != 0 {
		t.Errorf("%d of %d samples, %d breaks", sound, len(in)/2, breaks)
	}
}

func client(t *testing.T, a *ALSA, role uint32) *net.UnixConn {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: a.path(socketFile), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	message(t, conn, plugMagic, role, 0)
	return conn
}

func message(t *testing.T, conn net.Conn, op, gen, size uint32) {
	t.Helper()
	var b []byte
	for _, v := range []uint32{op, gen, size, 0} {
		b = binary.NativeEndian.AppendUint32(b, v)
	}
	if _, err := conn.Write(b); err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

func (d *alsaDevice) running() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, p := range d.plugs {
		if p.on {
			n++
		}
	}
	return n
}

func TestAStalledBotNeverBlocksTheMicrophone(t *testing.T) {
	a := shortALSA(t)
	d := openALSA(t, a)
	conn := client(t, a, 0)
	message(t, conn, plugStart, 1, 480)
	eventually(t, "never started", func() bool { return d.running() == 1 })
	frame := make([]byte, FrameBytes)
	start := time.Now()
	for range 500 {
		if err := d.WriteMic(frame); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("500 frames took %v", took)
	}
	if _, err := io.ReadFull(conn, make([]byte, FrameBytes*2)); err != nil {
		t.Fatalf("the stalled client was dropped: %v", err)
	}
}

func TestStoppingThrowsAwayTheVoiceNotYetPlayed(t *testing.T) {
	a := shortALSA(t)
	d := openALSA(t, a)
	conn := client(t, a, 1)
	loud := make([]byte, FrameBytes*4)
	for i := range loud {
		loud[i] = 9
	}
	message(t, conn, plugData, 1, uint32(len(loud)))
	_, _ = conn.Write(loud)
	message(t, conn, plugStart, 1, 480)
	eventually(t, "never started", func() bool { return d.running() == 1 })
	f := make([]byte, FrameBytes)
	if err := d.ReadSpeaker(f); err != nil || f[0] != 9 {
		t.Fatalf("%v %v", f[0], err)
	}
	var credit [8]byte
	if _, err := io.ReadFull(conn, credit[:]); err != nil || binary.NativeEndian.Uint32(credit[:]) != 1 || binary.NativeEndian.Uint32(credit[4:]) != FrameBytes/2 {
		t.Fatalf("credit %v %v", credit, err)
	}
	message(t, conn, plugStop, 1, 0)
	eventually(t, "never stopped", func() bool { return d.running() == 0 })
	if err := d.ReadSpeaker(f); err != nil || f[0] != 0 {
		t.Fatalf("old voice played: %v %v", f[0], err)
	}
}

func TestAClientThatBreaksTheRulesIsDropped(t *testing.T) {
	a := shortALSA(t)
	d := openALSA(t, a)
	for name, c := range map[string]struct{ role, op, size uint32 }{
		"unknown message":  {1, 99, 0},
		"sound on the mic": {0, plugData, 4},
		"too much sound":   {1, plugData, maxQueued + 2},
	} {
		conn := client(t, a, c.role)
		message(t, conn, c.op, 1, c.size)
		if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("%s: %v", name, err)
		}
	}
	eventually(t, "a dropped client is still listed", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return len(d.plugs) == 0 })
}

func TestClosingEndsTheAudioAndLeavesNothing(t *testing.T) {
	a := shortALSA(t)
	d := openALSA(t, a)
	conn := client(t, a, 0)
	if left, err := a.Leftover(); err != nil || left != nil {
		t.Fatalf("a call of this daemon was taken for a leftover: %+v %v", left, err)
	}
	d.Close()
	<-d.Done()
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("the bot side is still open")
	}
	if d.WriteMic(make([]byte, FrameBytes)) == nil || d.ReadSpeaker(make([]byte, FrameBytes)) == nil {
		t.Error("a closed device still works")
	}
	for _, f := range []string{ownerFile, socketFile} {
		if _, err := os.Stat(a.path(f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left behind: %v", f, err)
		}
	}
}

func TestACrashLeavesTheOwnerForTheNextDaemon(t *testing.T) {
	a := shortALSA(t)
	d := openALSA(t, a)
	_ = d
	next := &ALSA{Dir: a.Dir}
	left, err := next.Leftover()
	if err != nil || left == nil || *left != (Owner{"b", "r"}) {
		t.Fatalf("%+v %v", left, err)
	}
	if left, err := (&ALSA{Dir: a.Dir}).Leftover(); err != nil || left == nil {
		t.Fatalf("forgotten before it was hung up: %+v %v", left, err)
	}
	if err := next.Settled(); err != nil {
		t.Fatal(err)
	}
	if left, err := next.Leftover(); err != nil || left != nil {
		t.Fatalf("reported after it was hung up: %+v %v", left, err)
	}
	dev, err := next.Open(context.Background(), Owner{BotID: "b", RunID: "r2"}, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if err := next.Settled(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.path(ownerFile)); err != nil {
		t.Errorf("a late hang-up removed the record of the new call: %v", err)
	}
	dev.Close()
}

func TestTheCommittedPluginMatchesItsSource(t *testing.T) {
	raw, err := os.ReadFile("alsaplugin/SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 4 {
		t.Fatal(lines)
	}
	for _, l := range lines {
		sum, name, _ := strings.Cut(l, "  ")
		data, err := os.ReadFile(filepath.Join("alsaplugin", name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, runtime.GOARCH+".so") && !bytes.Equal(data, alsaPlugin) {
			t.Errorf("%s is not the embedded plugin", name)
		}
		if got := sha256.Sum256(data); hex.EncodeToString(got[:]) != sum {
			t.Errorf("%s changed; run alsaplugin/build.sh", name)
		}
	}
}

func TestOnlyTheSameUserMayConnect(t *testing.T) {
	a := shortALSA(t)
	d := openALSA(t, a)
	client(t, a, 0)
	eventually(t, "never listed", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return len(d.plugs) == 1 })
	d.mu.Lock()
	raw := d.plugs[0].raw
	d.mu.Unlock()
	if !peerIs(raw, os.Geteuid(), os.Getpid()) || peerIs(raw, os.Geteuid()+1, os.Getpid()) {
		t.Fatal("the peer's user is not checked")
	}
	if peerIs(raw, os.Geteuid(), os.Getpid()+1) || peerIs(raw, os.Geteuid(), 0) {
		t.Fatal("the peer's process is not checked")
	}
}

const (
	peerSocketEnv = "VOICECALL_TEST_PEER_SOCKET"
	peerOrphanEnv = "VOICECALL_TEST_PEER_ORPHAN_OF"
)

func TestMain(m *testing.M) {
	if path := os.Getenv(peerSocketEnv); path != "" {
		os.Exit(peerMain(path))
	}
	os.Exit(m.Run())
}

func peerMain(path string) int {
	if was, err := strconv.Atoi(os.Getenv(peerOrphanEnv)); err == nil {
		for end := time.Now().Add(3 * time.Second); os.Getppid() == was; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				return 4
			}
		}
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		return 3
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var b []byte
	for _, v := range []uint32{plugMagic, 0, 0, 0, plugStart, 1, 0, 0} {
		b = binary.NativeEndian.AppendUint32(b, v)
	}
	if _, err := conn.Write(b); err != nil {
		return 2
	}
	frame := make([]byte, FrameBytes)
	if _, err := io.ReadFull(conn, frame); err != nil {
		return 2
	}
	_, _ = os.Stdout.Write(frame)
	return 0
}

func peerProcess(a *ALSA) *exec.Cmd {
	cmd := exec.Command("sh", "-c", `read x <&3; exec "$0"`, os.Args[0])
	cmd.Env = append(os.Environ(), peerSocketEnv+"="+a.path(socketFile))
	return cmd
}

func feedMic(d *alsaDevice, frame []byte) (stop func()) {
	done := make(chan struct{})
	go func() {
		tick := time.NewTicker(frameTime)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				_ = d.WriteMic(frame)
			}
		}
	}()
	return func() { close(done) }
}

func TestTheSoundReachesOnlyTheCalledBotsProcess(t *testing.T) {
	a := shortALSA(t)
	d := openALSA(t, a)
	known := ramp(1)[:FrameBytes]
	defer feedMic(d, known)()

	mic := client(t, a, 0)
	message(t, mic, plugStart, 1, 0)
	got := make([]byte, FrameBytes)
	if _, err := io.ReadFull(mic, got); err != nil || !bytes.Equal(got, known) {
		t.Fatalf("the called process did not get the microphone: %v", err)
	}
	speaker := client(t, a, 1)
	message(t, speaker, plugStart, 1, 0)
	message(t, speaker, plugData, 1, uint32(len(known)))
	if _, err := speaker.Write(known); err != nil {
		t.Fatal(err)
	}
	heard := false
	for range 50 {
		f := make([]byte, FrameBytes)
		if err := d.ReadSpeaker(f); err != nil {
			t.Fatal(err)
		}
		if heard = bytes.Equal(f, known); heard {
			break
		}
	}
	if !heard {
		t.Fatal("the called process's voice did not arrive")
	}

	helper := peerProcess(a)
	var own bytes.Buffer
	helper.Stdout = &own
	(*alsaDevice)(nil).startAs(t, helper)
	if err := helper.Wait(); err != nil || !bytes.Equal(own.Bytes(), known) {
		t.Fatalf("a process started by the called one did not get the microphone: %v, %d bytes", err, own.Len())
	}

	other := exec.Command("sh", "-c", `read x <&3; `+peerOrphanEnv+`=$$ "$0" &`, os.Args[0])
	other.Env = append(os.Environ(), peerSocketEnv+"="+a.path(socketFile))
	var out bytes.Buffer
	other.Stdout = &out
	(*alsaDevice)(nil).startAs(t, other)
	if err := other.Wait(); err != nil || out.Len() != 0 {
		t.Fatalf("a process outside the called one's tree was served: %v, %d bytes", err, out.Len())
	}
	d.mu.Lock()
	refused := d.refused
	d.mu.Unlock()
	if refused != 1 {
		t.Fatalf("%d refusals, want the outside process and nothing else", refused)
	}
}

func TestOnlyTheCalledProcessAndWhatItStartedCount(t *testing.T) {
	me := os.Getpid()
	if !within(me, me) || !within(me, os.Getppid()) {
		t.Fatal("the process itself or its child is not counted")
	}
	if within(os.Getppid(), me) || within(me, 0) || within(1, me) || within(me, me+1) {
		t.Fatal("a process outside the tree is counted")
	}
}

func TestAnotherProcessIsServedOnlyWhenItIsTheCalledOne(t *testing.T) {
	a := shortALSA(t)
	dev, err := a.Open(context.Background(), Owner{BotID: "b", RunID: "r"}, 0)
	if errors.Is(err, ErrAudioMissing) {
		t.Skip("libasound is not installed")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dev.Close)
	d := dev.(*alsaDevice)
	known := ramp(1)[:FrameBytes]
	defer feedMic(d, known)()
	called := peerProcess(a)
	var out bytes.Buffer
	called.Stdout = &out
	d.startAs(t, called)
	if err := called.Wait(); err != nil || !bytes.Equal(out.Bytes(), known) {
		t.Fatalf("the called process did not get the microphone: %v, %d bytes", err, out.Len())
	}
	conn, err := net.Dial("unix", a.path(socketFile))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("this process is not the called one, yet it was kept: %v", err)
	}
}

func TestSilentConnectionsAreBoundedAndNotTakenForTheBot(t *testing.T) {
	a := shortALSA(t)
	d := openALSA(t, a)
	for range maxPlugs {
		conn, err := net.Dial("unix", a.path(socketFile))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	}
	eventually(t, "never listed", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return len(d.plugs) == maxPlugs })
	if used, _ := d.InUse(context.Background()); used {
		t.Error("a connection that said nothing was taken for the bot")
	}
	conn, err := net.Dial("unix", a.path(socketFile))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("one too many: %v", err)
	}
}
