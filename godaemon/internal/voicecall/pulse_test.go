package voicecall

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func realPulse(t *testing.T) *Pulse {
	t.Helper()
	p := NewPulse(t.TempDir())
	root := os.Getenv("VOICECALL_PULSE_ROOT")
	if root == "" {
		if !p.installed() {
			t.Skip("PulseAudio is not installed; set VOICECALL_PULSE_ROOT to an unpacked copy")
		}
		return p
	}
	dir, err := os.MkdirTemp("/tmp", "vc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	lib := filepath.Join(root, "usr/lib/x86_64-linux-gnu")
	mods, _ := filepath.Glob(filepath.Join(root, "usr/lib/pulse-*/modules"))
	if len(mods) != 1 {
		t.Fatalf("modules %v", mods)
	}
	p.Dir = Dir(dir)
	p.Args = []string{"-p", mods[0]}
	p.Plugin = filepath.Join(lib, "alsa-lib/libasound_module_pcm_pulse.so")
	p.Env = []string{"LD_LIBRARY_PATH=" + strings.Join([]string{lib, lib + "/pulseaudio", mods[0]}, ":")}
	p.LookBin = func(name string) (string, error) { return exec.LookPath(filepath.Join(root, "usr/bin", name)) }
	return p
}

func alsa(t *testing.T, p *Pulse, tool string, args ...string) *exec.Cmd {
	t.Helper()
	bin, err := exec.LookPath(tool)
	if root := os.Getenv("VOICECALL_PULSE_ROOT"); err != nil && root != "" {
		bin, err = exec.LookPath(filepath.Join(root, "usr/bin", tool))
	}
	if err != nil {
		t.Skip("no " + tool)
	}
	cmd := exec.Command(bin, append([]string{"-q", "-t", "raw", "-f", "S16_LE", "-r", "24000", "-c", "1"}, args...)...)
	home := t.TempDir()
	cmd.Env = append([]string{"HOME=" + home, "ALSA_CONFIG_PATH=" + p.path(alsaFile), "PULSE_COOKIE=" + p.path(cookieFile)}, p.Env...)
	t.Cleanup(func() {
		if left, _ := filepath.Glob(home + "/.config/*"); len(left) != 0 {
			t.Errorf("the audio client wrote to HOME: %v", left)
		}
	})
	return cmd
}

func loud(f []byte) bool {
	for i := 1; i < len(f); i += 2 {
		if v := int8(f[i]); v > 20 || v < -20 {
			return true
		}
	}
	return false
}

func TestPulseCarriesBothDirectionsAndStops(t *testing.T) {
	p := realPulse(t)
	dev, err := p.Open(context.Background(), Owner{BotID: "b", RunID: "r"})
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if used, err := dev.InUse(context.Background()); err != nil || used {
		t.Fatalf("in use before the bot opens it: %v %v", used, err)
	}
	tone := make([]byte, FrameBytes)
	for i := 1; i < len(tone); i += 2 {
		tone[i] = 64
		if i%16 > 8 {
			tone[i] = 192
		}
	}
	silence := make([]byte, FrameBytes)
	stop := make(chan struct{})
	mark := make(chan time.Time, 1)
	go func() {
		tick := time.NewTicker(frameTime)
		defer tick.Stop()
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			f := silence
			if n >= 75 && n < 80 {
				f = tone
				if n == 75 {
					mark <- time.Now()
				}
			}
			if dev.WriteMic(f) != nil {
				return
			}
		}
	}()
	rec := alsa(t, p, "arecord", "-B", "100000", "-")
	out, err := rec.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Start(); err != nil {
		t.Fatal(err)
	}
	heard := make(chan time.Time, 1)
	go func() {
		buf := make([]byte, 480)
		for {
			if _, err := out.Read(buf); err != nil {
				return
			}
			if loud(buf) {
				heard <- time.Now()
				return
			}
		}
	}()
	sent := <-mark
	if used, err := dev.InUse(context.Background()); err != nil || !used {
		t.Fatalf("not in use while the bot records: %v %v", used, err)
	}
	select {
	case at := <-heard:
		t.Logf("microphone delay %v", at.Sub(sent))
		if at.Sub(sent) > 300*time.Millisecond {
			t.Errorf("microphone delay %v", at.Sub(sent))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the bot side heard nothing")
	}
	_ = rec.Process.Kill()
	_ = rec.Wait()
	close(stop)

	play := alsa(t, p, "aplay", "-B", "100000", "-")
	in, err := play.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := play.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		for range 50 {
			_, _ = in.Write(tone)
		}
		_ = in.Close()
	}()
	frame, found := make([]byte, FrameBytes), false
	for limit := time.Now().Add(3 * time.Second); !found && time.Now().Before(limit); {
		if err := dev.ReadSpeaker(frame); err != nil {
			t.Fatal(err)
		}
		found = loud(frame)
	}
	if !found {
		t.Fatal("the phone side heard nothing")
	}
	_ = play.Wait()

	pid := dev.(*pulseDevice).procs[0].Process.Pid
	dev.Close()
	if _, _, alive := procFacts(pid); alive {
		t.Fatal("the audio server outlived the call")
	}
	for _, f := range []string{ownerFile, socketFile} {
		if _, err := os.Stat(p.path(f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left behind: %v", f, err)
		}
	}
}

func TestPulseLeftFromACrashIsReplaced(t *testing.T) {
	p := realPulse(t)
	first, err := p.Open(context.Background(), Owner{BotID: "b", RunID: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if left, err := p.CleanupLeftover(context.Background()); err != nil || left != nil {
		t.Fatalf("a call of this daemon was taken for a leftover: %+v %v", left, err)
	}
	next := &Pulse{Dir: p.Dir, Env: p.Env, Args: p.Args, Plugin: p.Plugin, LookBin: p.LookBin}
	left, err := next.CleanupLeftover(context.Background())
	if err != nil || left == nil || left.BotID != "b" || left.RunID != "r" {
		t.Fatalf("%+v %v", left, err)
	}
	select {
	case <-first.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the leftover server is still running")
	}
	first.Close()
	second, err := next.Open(context.Background(), Owner{BotID: "b", RunID: "r2"})
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
}

func TestCleanupStopsOnlyTheRecordedProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	p := NewPulse(t.TempDir())
	if err := p.Prepare(); err != nil {
		t.Fatal(err)
	}
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = other.Wait(); close(exited) }()
	defer func() { _ = other.Process.Kill(); <-exited }()
	start, line, ok := newProcFacts(other.Process.Pid)
	if !ok {
		t.Fatal("no process facts")
	}
	write := func(r ownerRecord) {
		raw, _ := json.Marshal(r)
		if err := os.WriteFile(p.path(ownerFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	good := ownerRecord{Owner: Owner{"b", "r"}, PID: other.Process.Pid, Start: start, Cmdline: line}
	for _, edit := range []func(r *ownerRecord){
		func(r *ownerRecord) { r.Start = "1" },
		func(r *ownerRecord) { r.Cmdline = "pulseaudio\x00" },
		func(r *ownerRecord) { r.Start = "" },
	} {
		r := good
		edit(&r)
		write(r)
		if _, err := p.CleanupLeftover(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := other.Process.Signal(syscall.Signal(0)); err != nil {
			t.Fatal("a process that is not ours was stopped")
		}
	}
	write(good)
	if left, err := p.CleanupLeftover(context.Background()); err != nil || left == nil {
		t.Fatalf("%v %v", left, err)
	}
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("the recorded process was not stopped")
	}
}

func TestPreparedFilesArePrivate(t *testing.T) {
	p := NewPulse(t.TempDir())
	if err := p.Prepare(); err != nil {
		t.Fatal(err)
	}
	conf := p.path(alsaFile)
	if !UsesCallAudio(map[string]string{"ALSA_CONFIG_PATH": conf}) || UsesCallAudio(map[string]string{"ALSA_CONFIG_PATH": "/etc/asound.conf"}) || UsesCallAudio(nil) {
		t.Fatal("the voice identity is recognised by its ALSA file")
	}
	if runtime.GOOS == "windows" {
		return
	}
	for path, want := range map[string]os.FileMode{p.Dir: 0o700, conf: 0o600} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v %v", path, st.Mode(), err)
		}
	}
}
