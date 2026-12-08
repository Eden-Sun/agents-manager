package remotecargo

import (
	"bufio"
	"strings"
	"testing"
)

func TestReadHandshakeParsesAFixtureWithOutcomeTheSameWayTheLegacyParserDid(t *testing.T) {
	t.Parallel()
	out := "Welcome!\nROOT\t/r\nDIR\t/r/0123456789abcdef/shared\tfeedfacefeedfacefeedfacefeedface\nSLOT\t2\t3\nD\t/r/00000000000000aa/111\t0\t1\t-3\nD\t/r/00000000000000aa/222\t1\t0\t900\nF\t500\t1000\nOUTCOME\tshared\t153\t0\nEND\n"
	hs, obs, err := readHandshake(bufio.NewReader(strings.NewReader(out)))
	if err != nil {
		t.Fatal(err)
	}
	if hs.Root != "/r" || hs.Dir != "/r/0123456789abcdef/shared" || hs.Token != "feedfacefeedfacefeedfacefeedface" {
		t.Fatalf("handshake = %+v", hs)
	}
	if !hs.HasSlot || hs.Slot != 2 || hs.SlotMax != 3 {
		t.Fatalf("slot = %+v", hs)
	}
	if !hs.HasDisk || hs.DiskFree != 500 || hs.DiskTotal != 1000 {
		t.Fatalf("disk = %+v", hs)
	}
	if len(hs.Dirs) != 2 || hs.Dirs[0].IdleSecs != 0 || hs.Dirs[1].IdleSecs != 900 || !hs.Dirs[1].Locked || !hs.Dirs[0].Busy {
		t.Fatalf("dirs = %+v", hs.Dirs)
	}
	if obs.Outcome != "shared" || obs.SharedWaitSec == nil || *obs.SharedWaitSec != 153 || obs.SlotWaitSec == nil || *obs.SlotWaitSec != 0 {
		t.Fatalf("obs = %+v", obs)
	}
}

func TestReadHandshakeWithoutOutcomeLineLeavesTheObservationEmpty(t *testing.T) {
	t.Parallel()
	out := "Welcome!\nROOT\t/r\nDIR\t/r/0123456789abcdef/shared\tfeedfacefeedfacefeedfacefeedface\nSLOT\t1\t3\nEND\n"
	hs, obs, err := readHandshake(bufio.NewReader(strings.NewReader(out)))
	if err != nil {
		t.Fatal(err)
	}
	if hs.Dir != "/r/0123456789abcdef/shared" {
		t.Fatalf("dir = %s", hs.Dir)
	}
	if obs.Outcome != "" || obs.SharedWaitSec != nil || obs.SlotWaitSec != nil {
		t.Fatalf("an old guard sends no outcome: %+v", obs)
	}
}

func TestReadHandshakeWithOutcomeControlLineRecordsBothWaits(t *testing.T) {
	t.Parallel()
	out := "ROOT\t/r\nDIR\t/r/0123456789abcdef/shared\tfeedfacefeedfacefeedfacefeedface\nSLOT\t2\t3\nOUTCOME\tshared\t153\t0\nEND\n"
	hs, obs, err := readHandshake(bufio.NewReader(strings.NewReader(out)))
	if err != nil {
		t.Fatal(err)
	}
	if hs.Dir != "/r/0123456789abcdef/shared" {
		t.Fatalf("dir = %s", hs.Dir)
	}
	if obs.Outcome != "shared" || obs.SharedWaitSec == nil || *obs.SharedWaitSec != 153 || obs.SlotWaitSec == nil || *obs.SlotWaitSec != 0 {
		t.Fatalf("obs = %+v", obs)
	}
}

func TestReadHandshakeObservedCapturesQueueFullOutcomeBeforeEOF(t *testing.T) {
	t.Parallel()
	out := "OUTCOME\tqueue_full\t900\t4\n"
	_, obs, err := readHandshake(bufio.NewReader(strings.NewReader(out)))
	if err == nil {
		t.Fatal("must fail due to EOF before DIR/END")
	}
	if obs.Outcome != "queue_full" || obs.SharedWaitSec == nil || *obs.SharedWaitSec != 900 || obs.SlotWaitSec == nil || *obs.SlotWaitSec != 4 {
		t.Fatalf("obs = %+v", obs)
	}
}

func TestReadHandshakeSkipsLoginNoiseAndFailsIfTheGuardDiesFirst(t *testing.T) {
	t.Parallel()
	out := "Welcome!\nQ\nQ\nROOT\t/r\nDIR\t/r/0123456789abcdef/shared\tfeedfacefeedfacefeedfacefeedface\nSLOT\t3\t6\n" +
		"D\t/r/00000000000000aa/111\t0\t1\t-3\nD\t/r/00000000000000aa/222\t1\t0\t900\n" +
		"F\t500\t1000\nEND\nD\t/late\t0\t0\t9\n"
	hs, _, err := readHandshake(bufio.NewReader(strings.NewReader(out)))
	if err != nil {
		t.Fatal(err)
	}
	if !hs.HasSlot || hs.Slot != 3 || hs.SlotMax != 6 || hs.Root != "/r" || hs.Dir != "/r/0123456789abcdef/shared" || hs.Token != "feedfacefeedfacefeedfacefeedface" {
		t.Fatalf("handshake = %+v", hs)
	}
	if !hs.HasDisk || hs.DiskFree != 500 || hs.DiskTotal != 1000 {
		t.Fatalf("disk = %+v", hs)
	}
	if len(hs.Dirs) != 2 || !hs.Dirs[0].Busy || hs.Dirs[0].Locked || hs.Dirs[1].Busy || !hs.Dirs[1].Locked || hs.Dirs[1].IdleSecs != 900 {
		t.Fatalf("dirs = %+v", hs.Dirs)
	}
	if _, _, err := readHandshake(bufio.NewReader(strings.NewReader("ROOT\t/r\nEND\n"))); err == nil {
		t.Fatal("a handshake without a directory must fail")
	}
}

func TestCargoEngineUsesTheLegacyRemoteScriptUnchanged(t *testing.T) {
	t.Parallel()
	argv := []string{"test", "-p", "xtask"}
	expected := `d=/r/job; g=$(ps -o pgid= -p $$ | tr -d ' ') && printf '%s\n' "$g" > "$d.pgid-feedfacefeedfacefeedfacefeedface" && [ "$(cat "$d.owner" 2>/dev/null)" = feedfacefeedfacefeedfacefeedface ] || { echo 'agents-manager: 遠端工作目錄已經還回去了（helper 中途被砍？），不跑 cargo' >&2; exit 126; }; cd "$d"/'' && PATH="$HOME/.cargo/bin:$PATH" CARGO_BUILD_JOBS=2 RUST_TEST_THREADS=4 env -u CARGO_TARGET_DIR -u CARGO_BUILD_TARGET_DIR -u CARGO_BUILD_BUILD_DIR cargo --config 'build.target-dir="/r/job/target"' --config 'build.build-dir="/r/job/target"' test -p xtask`
	if got := cargoRunScript("/r/job", "", "feedfacefeedfacefeedfacefeedface", 2, 4, argv); got != expected {
		t.Fatalf("legacy script changed:\n got: %s\nwant: %s", got, expected)
	}
}
