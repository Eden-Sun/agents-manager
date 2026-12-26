//go:build !windows

package hookrecv

import (
	"bufio"
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const testRoot = ".config/agents-manager"

func claim(t *testing.T) string {
	t.Helper()
	s, err := ClaimScript("botX", testRoot)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func ack(t *testing.T) string {
	t.Helper()
	s, err := AckScript("botX", testRoot)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSpoolLinesAndTheStatusSlotComeApart(t *testing.T) {
	d := ParseDrainOutput("{\"bot_id\":\"b\"}\n{\"bot_id\":\"b\",\"provider\":\"claude\"}\n\n---AM-STATUS---\n{\n  \"session_id\": \"s\"\n}\n")
	if len(d.Lines) != 2 || val(d.Status) != "{\n  \"session_id\": \"s\"\n}" || d.StuckBytes != nil {
		t.Fatal(d.Lines, val(d.Status))
	}
}

func TestOutputWithoutTheMarkerIsAllSpool(t *testing.T) {
	d := ParseDrainOutput("{\"bot_id\":\"b\"}\n")
	if !slices.Equal(d.Lines, []string{`{"bot_id":"b"}`}) || d.Status != nil {
		t.Fatal(d.Lines)
	}
	if d = ParseDrainOutput(""); len(d.Lines) != 0 || d.Status != nil {
		t.Fatal("empty")
	}
	if d = ParseDrainOutput("AM_FOLD_STUCK x\n"); d.StuckBytes == nil || *d.StuckBytes != -1 {
		t.Fatal("stuck without a size")
	}
}

func TestAnEmptyStatusSlotIsNoStatus(t *testing.T) {
	if ParseDrainOutput("---AM-STATUS---\n\n").Status != nil {
		t.Fatal("status")
	}
}

func TestTheStatusSlotBecomesAClaudeStatuslineHook(t *testing.T) {
	b, ok := StatusBody("bot1", `{"session_id":"s"}`, "now")
	if !ok || b.Provider != "claude" || b.BotID != "bot1" || val(b.ReceivedAt) != "now" || Classify(b.Provider, b.Payload).Type != StatusLine {
		t.Fatal(b, ok)
	}
	for _, bad := range []string{"not json", "3"} {
		if _, ok := StatusBody("bot1", bad, "now"); ok {
			t.Fatal(bad)
		}
	}
}

func at(d time.Duration) ports.MonoTime { return ports.MonoTime(d) }

func TestASecondTriggerInsideTheWindowIsMerged(t *testing.T) {
	var g DrainGate
	if !g.Admit(at(0)) || g.Admit(at(200*time.Millisecond)) || g.Admit(at(900*time.Millisecond)) {
		t.Fatal("window")
	}
	if !g.TakeAgain() || g.TakeAgain() {
		t.Fatal("the flag is consumed once")
	}
	if !g.Admit(at(DrainWindow+time.Millisecond)) || g.again {
		t.Fatal("after the window")
	}
}

func TestIdleDrainGatesAreDropped(t *testing.T) {
	old, recent := at(0), at(drainGateKeep)
	gates := map[string]*DrainGate{"old": {last: &old}, "recent": {last: &recent}, "owes": {last: &old, again: true}}
	PruneGates(gates, at(drainGateKeep+time.Second))
	if _, ok := gates["old"]; ok || gates["recent"] == nil || gates["owes"] == nil {
		t.Fatal(gates)
	}
}

func TestMalformedSpoolLogContextDoesNotRepeatPayloadText(t *testing.T) {
	secret := `{"payload":{"prompt":"PRIVATE-HOOK-PROMPT-641"}}`
	got := SpoolLineLogContext(secret)
	if strings.Contains(got, "PRIVATE") || got != "malformed spool record: 48 bytes (payload omitted)" {
		t.Fatal(got)
	}
}

func TestReadSpoolLineDropsAnOversizedLineAndKeepsReading(t *testing.T) {
	data := append(bytes.Repeat([]byte{'x'}, MaxSpoolLine+1), '\n')
	data = append(data, bytes.Repeat([]byte{'y'}, MaxSpoolLine)...)
	data = append(data, "\nok\n\ntail"...)
	r := bufio.NewReaderSize(bytes.NewReader(data), 4096)
	next := func() SpoolLine {
		line, ok, err := ReadSpoolLine(r)
		if !ok || err != nil {
			t.Fatal(ok, err)
		}
		return line
	}
	if big := next(); !big.Oversized || len(big.Bytes) != 0 {
		t.Fatal("oversized")
	}
	if edge := next(); edge.Oversized || len(edge.Bytes) != MaxSpoolLine {
		t.Fatal("edge")
	}
	for _, want := range []string{"ok", "", "tail"} {
		if got := next(); string(got.Bytes) != want {
			t.Fatalf("%q != %q", got.Bytes, want)
		}
	}
	if _, ok, err := ReadSpoolLine(r); ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestTheDrainScriptsRejectUnsafeIDs(t *testing.T) {
	for _, id := range []string{"../..", "x/y", `..\..`, "", `x";id`} {
		if _, err := ClaimScript(id, testRoot); err == nil {
			t.Error("claim accepted", id)
		}
		if _, err := AckScript(id, testRoot); err == nil {
			t.Error("ack accepted", id)
		}
	}
}

func TestTheClaimScriptNeverDeletesTheSpoolItJustRead(t *testing.T) {
	s, a := claim(t), ack(t)
	if !strings.Contains(s, `tail -c "+$((offset+1))" "$f.replaying"`) || strings.Contains(s, `rm -f "$f.replaying"`) || !strings.Contains(s, `mv "$s" "$s.replaying"`) {
		t.Fatal(s)
	}
	if !strings.Contains(a, `rm -f "$d/hook-spool.jsonl.replaying"`) || strings.Contains(a, "cat ") {
		t.Fatal(a)
	}
}

func TestTheClaimScriptTakesTheSpoolAndTheStatusSlot(t *testing.T) {
	s := claim(t)
	for _, want := range []string{`bots/"'botX'`, `"$HOME/.config/agents-manager/bots/"`, `mv "$f" "$f.claim"`, "hook-status.json", statusMarker} {
		if !strings.Contains(s, want) {
			t.Error(want)
		}
	}
	if strings.Contains(s, `rm -f "$f";`) {
		t.Error("claim removes the live spool")
	}
	iso, err := ClaimScript("botX", testRoot+"/instances/a1b2")
	if err != nil || !strings.Contains(iso, `"$HOME/.config/agents-manager/instances/a1b2/bots/"`) {
		t.Fatal(err)
	}
	if !strings.Contains(ScanScript(testRoot), `"$HOME/.config/agents-manager/bots"/*/`) {
		t.Fatal("scan root")
	}
}

type remote struct {
	t                     *testing.T
	home, bin, dir, spool string
}

func newRemote(t *testing.T) remote {
	home := t.TempDir()
	r := remote{t: t, home: home, bin: filepath.Join(home, "bin"), dir: filepath.Join(home, testRoot, "bots", "botX")}
	r.spool = filepath.Join(r.dir, "hook-spool.jsonl")
	r.mkdir(r.dir)
	r.mkdir(r.bin)
	return r
}

func (r remote) mkdir(path string) {
	if err := os.MkdirAll(path, 0o755); err != nil {
		r.t.Fatal(err)
	}
}

func (r remote) write(path, text string) {
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r remote) read(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func (r remote) exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (r remote) sh(script string) string {
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = []string{"HOME=" + r.home, "PATH=" + r.bin + ":" + os.Getenv("PATH")}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatal(err, stderr.String())
	}
	return string(out)
}

func TestTheRemoteFoldDoesNotGlueLinesTogether(t *testing.T) {
	r := newRemote(t)
	r.write(r.spool+".replaying", "TORN")
	r.write(r.spool, "NEXT\n")
	if out := r.sh(claim(t)); !slices.Contains(lines(out), "NEXT") {
		t.Fatalf("%q", out)
	}
}

func TestTheScanSeesAPerFileSpool(t *testing.T) {
	r := newRemote(t)
	sd := filepath.Join(r.dir, "hook-spool.d")
	r.mkdir(sd)
	r.write(filepath.Join(sd, "1-1.json"), "{}\n")
	if out := r.sh(ScanScript(testRoot)); !slices.Contains(lines(out), "botX") {
		t.Fatalf("%q", out)
	}
	if err := os.Remove(filepath.Join(sd, "1-1.json")); err != nil {
		t.Fatal(err)
	}
	if out := r.sh(ScanScript(testRoot)); slices.Contains(lines(out), "botX") {
		t.Fatalf("%q", out)
	}
}

func TestThePerFileSpoolIsClaimedThenAcked(t *testing.T) {
	r := newRemote(t)
	sd, rd := filepath.Join(r.dir, "hook-spool.d"), filepath.Join(r.dir, "hook-spool.replaying")
	r.mkdir(sd)
	r.write(filepath.Join(sd, "100-1.json"), "ONE\n")
	r.write(filepath.Join(sd, "200-2.json"), "TWO\n")
	out := r.sh(claim(t))
	if !strings.Contains(out, "ONE") || !strings.Contains(out, "TWO") || r.exists(filepath.Join(sd, "100-1.json")) ||
		!r.exists(filepath.Join(rd, "100-1.json")) || !r.exists(filepath.Join(rd, "200-2.json")) {
		t.Fatal(out)
	}
	r.write(filepath.Join(sd, "300-3.json"), "LATE\n")
	r.sh(ack(t))
	if r.exists(filepath.Join(rd, "100-1.json")) || r.read(filepath.Join(sd, "300-3.json")) != "LATE\n" {
		t.Fatal("ack")
	}
	if again := r.sh(claim(t)); !strings.Contains(again, "LATE") || strings.Contains(again, "ONE") {
		t.Fatal(again)
	}
}

func TestTheRemoteClaimScriptFoldsALeftoverClaimFile(t *testing.T) {
	r := newRemote(t)
	r.write(r.spool+".claim", "STRANDED\n")
	if out := r.sh(claim(t)); !strings.Contains(out, "STRANDED") || r.exists(r.spool+".claim") {
		t.Fatal(out)
	}
}

func TestTheRemoteClaimCleansStaleTempSpoolFiles(t *testing.T) {
	r := newRemote(t)
	sd := filepath.Join(r.dir, "hook-spool.d")
	r.mkdir(sd)
	stale, fresh := filepath.Join(sd, ".tmp.abandoned"), filepath.Join(sd, ".tmp.active")
	r.write(stale, "partial secret payload")
	r.write(fresh, "active writer payload")
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	r.sh(claim(t))
	if r.exists(stale) || !r.exists(fresh) {
		t.Fatal("temp cleanup")
	}
}

func TestTheReplayingFileTheClaimScriptCreatesIsPrivate(t *testing.T) {
	r := newRemote(t)
	r.write(r.spool, "A\n")
	r.sh("umask 022\n" + claim(t))
	info, err := os.Stat(r.spool + ".replaying")
	if err != nil || info.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0o600 {
		t.Fatal(info.Mode(), err)
	}
}

func TestAClaimThatCannotBeFoldedReportsItselfAsStuck(t *testing.T) {
	r := newRemote(t)
	r.write(r.spool+".claim", "OLD-CLAIM\n")
	r.mkdir(r.spool + ".replaying")
	d := ParseDrainOutput(r.sh(claim(t)))
	if d.StuckBytes == nil || *d.StuckBytes != 10 || len(d.Lines) != 0 {
		t.Fatal(d.StuckBytes, d.Lines)
	}
	if err := os.Remove(r.spool + ".replaying"); err != nil {
		t.Fatal(err)
	}
	if d = ParseDrainOutput(r.sh(claim(t))); d.StuckBytes != nil {
		t.Fatal(*d.StuckBytes)
	}
}

func TestAClaimThatCouldNotBeFoldedIsNeverOverwrittenByTheNextSpool(t *testing.T) {
	r := newRemote(t)
	r.write(r.spool+".claim", "OLD-CLAIM\n")
	r.mkdir(r.spool + ".replaying")
	r.write(r.spool, "NEW\n")
	r.sh(claim(t))
	if r.read(r.spool+".claim") != "OLD-CLAIM\n" || r.read(r.spool) != "NEW\n" {
		t.Fatal("copy overwritten")
	}
}

func TestTheRemoteClaimScriptKeepsALineAppendedInsideTheWindow(t *testing.T) {
	r := newRemote(t)
	r.write(r.spool+".replaying", "OLD\n")
	r.write(r.spool, "A\n")
	stub := "#!/bin/sh\n" +
		"if [ ! -f \"$HOME/.armed\" ]; then : > \"$HOME/.armed\"; printf '%s' " + herdr.ShQuote("LATE\n") + " >> " + herdr.ShQuote(r.spool) + "; fi\n" +
		"for a in \"$@\"; do case \"$a\" in -*) ;; \"$HOME\"/*) ;; *) echo \"refusing $a\" >&2; exit 1;; esac; done\n" +
		"exec /bin/rm \"$@\"\n"
	if err := os.WriteFile(filepath.Join(r.bin, "rm"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	if out := r.sh(claim(t)); !strings.Contains(out, "OLD") || !strings.Contains(out, "A") {
		t.Fatal(out)
	}
	r.sh(ack(t))
	if left := r.read(r.spool); !strings.Contains(left, "LATE") {
		t.Fatalf("%q", left)
	}
	if again := r.sh(claim(t)); !strings.Contains(again, "LATE") || strings.Contains(again, "OLD") {
		t.Fatal(again)
	}
}

func TestAckOnlyRemovesTheTransferredPrefix(t *testing.T) {
	r := newRemote(t)
	sd, rd := filepath.Join(r.dir, "hook-spool.d"), filepath.Join(r.dir, "hook-spool.replaying")
	r.mkdir(sd)
	r.mkdir(rd)
	want := []string{}
	for i := range 9 {
		value := strings.Repeat(string(rune('A'+i)), 200<<10)
		want = append(want, value)
		if i < 5 {
			continue
		}
		dir := sd
		if i < 7 {
			dir = rd
		}
		r.write(filepath.Join(dir, value[:1]+".json"), value+"\n")
	}
	r.write(r.spool, strings.Join(want[:5], "\n")+"\n")
	var got []string
	for range 12 {
		first := r.sh(claim(t))
		if len(first) > 1<<20 {
			t.Fatal("unbounded transfer", len(first))
		}
		again := r.sh(claim(t))
		if first != again {
			t.Fatal("retry changed the batch")
		}
		d := ParseDrainOutput(again)
		if len(d.Lines) == 0 {
			break
		}
		got = append(got, d.Lines...)
		r.sh(ack(t))
	}
	if !slices.Equal(got, want) {
		t.Fatal("lost, repeated or reordered records", len(got))
	}
}

func TestUnexpectedSpoolFilenameDoesNotBlockLaterEvents(t *testing.T) {
	for _, dir := range []string{"hook-spool.d", "hook-spool.replaying"} {
		t.Run(dir, func(t *testing.T) {
			r := newRemote(t)
			sd := filepath.Join(r.dir, dir)
			r.mkdir(sd)
			bad := filepath.Join(sd, "a with\nnewline.json")
			r.write(bad, "BAD\n")
			r.write(filepath.Join(sd, "z.json"), "GOOD\n")
			d := ParseDrainOutput(r.sh(claim(t)))
			if d.StuckBytes == nil || *d.StuckBytes != 4 || !slices.Equal(d.Lines, []string{"GOOD"}) {
				t.Fatal(d)
			}
			r.sh(ack(t))
			if r.read(bad) != "BAD\n" {
				t.Fatal("unexpected file changed")
			}
			if again := ParseDrainOutput(r.sh(claim(t))); again.StuckBytes == nil || len(again.Lines) != 0 {
				t.Fatal(again)
			}
		})
	}
}
