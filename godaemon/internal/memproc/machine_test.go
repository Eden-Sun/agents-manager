package memproc

import (
	"math"
	"strings"
	"testing"
)

func TestMacOSMachineMemoryComesFromMemsizeAndVMStat(t *testing.T) {
	out := "17179869184\n" +
		"Mach Virtual Memory Statistics: (page size of 16384 bytes)\n" +
		"Pages free:                                     8261.\n" +
		"Pages active:                                 329793.\n" +
		"Pages inactive:                               299465.\n" +
		"Pages speculative:                             29406.\n" +
		"Pages throttled:                                   0.\n" +
		"Pages wired down:                             169646.\n" +
		"Pages purgeable:                                 809.\n"
	m := parseMachine(out)
	if m == nil {
		t.Fatal("machine not parsed")
	}
	if m.TotalBytes != 17179869184 {
		t.Fatalf("total %d", m.TotalBytes)
	}
	if want := uint64(8261+299465+29406+809) * 16384; m.AvailableBytes != want {
		t.Fatalf("available %d want %d", m.AvailableBytes, want)
	}
}

func TestLinuxMachineMemoryComesFromMeminfo(t *testing.T) {
	out := "MemTotal:       16316412 kB\nMemFree:          812344 kB\nMemAvailable:    9381234 kB\nBuffers:          123456 kB\n"
	m := parseMachine(out)
	if m == nil || m.TotalBytes != 16316412*1024 || m.AvailableBytes != 9381234*1024 {
		t.Fatalf("%+v", m)
	}
	if m.CPUPct != nil {
		t.Fatalf("cpu %v", *m.CPUPct)
	}
}

func TestLinuxCPUUsageComesFromProcStatDelta(t *testing.T) {
	out := "MemTotal:       16316412 kB\n" +
		"MemAvailable:    9381234 kB\n" +
		"cpu  1000 100 500 8000 400 0 0 0 0 0\n" +
		"cpu  1150 100 580 8650 520 0 0 0 0 0\n"
	m := parseMachine(out)
	if m == nil || m.CPUPct == nil {
		t.Fatalf("%+v", m)
	}
	if cpu := float64(*m.CPUPct); math.Abs(cpu-23.0) > 0.01 {
		t.Fatalf("expected ~23%%, got %v", cpu)
	}
}

func TestMacOSCPUUsageComesFromSecondTopSample(t *testing.T) {
	out := "17179869184\n" +
		"Mach Virtual Memory Statistics: (page size of 16384 bytes)\n" +
		"Pages free:                                     8261.\n" +
		"Pages inactive:                               299465.\n" +
		"Pages speculative:                             29406.\n" +
		"Pages purgeable:                                 809.\n" +
		"CPU usage: 11.11% user, 22.22% sys, 66.66% idle\n" +
		"CPU usage: 14.25% user, 9.75% sys, 76.0% idle\n"
	m := parseMachine(out)
	if m == nil || m.CPUPct == nil || m.TotalBytes != 17179869184 {
		t.Fatalf("%+v", m)
	}
	if cpu := float64(*m.CPUPct); math.Abs(cpu-24.0) > 0.01 {
		t.Fatalf("expected 24%%, got %v", cpu)
	}
}

func TestMissingOrSingleCPUSampleKeepsMemoryIntact(t *testing.T) {
	m1 := parseMachine("MemTotal:       1048576 kB\nMemAvailable:    524288 kB\ncpu  1000 0 0 9000 0 0 0 0 0 0\n")
	if m1 == nil || m1.TotalBytes != 1048576*1024 || m1.CPUPct != nil {
		t.Fatalf("%+v", m1)
	}
	m2 := parseMachine("17179869184\nPages free: 8261.\nCPU usage: 10.0% user, 5.0% sys, 85.0% idle\n")
	if m2 == nil || m2.TotalBytes != 17179869184 || m2.CPUPct != nil {
		t.Fatalf("%+v", m2)
	}
}

func TestAnUnreadableMachineSectionIsNil(t *testing.T) {
	if parseMachine("") != nil {
		t.Fatal("empty section")
	}
	if parseMachine("sh: sysctl: command not found\n") != nil {
		t.Fatal("error text")
	}
}

func TestOneSampleCarriesBothSectionsAndTheOldFormatStillParses(t *testing.T) {
	ps := "  100   1  2048 /opt/homebrew/bin/herdr --session x\n"
	out := machineMark + "\nMemTotal:       1048576 kB\nMemAvailable:    524288 kB\n" + psMark + "\n" + ps
	h := sumHerdr(out, "local")
	if h.HerdrBytes != 2048*1024 {
		t.Fatalf("ps section: %+v", h)
	}
	if h.Machine == nil || h.Machine.TotalBytes != 1048576*1024 || h.Machine.AvailableBytes != 524288*1024 {
		t.Fatalf("machine section: %+v", h.Machine)
	}
	old := sumHerdr(ps, "local")
	if old.HerdrBytes != 2048*1024 || old.Machine != nil {
		t.Fatalf("old format: %+v", old)
	}
}

func TestBrowsersCountRenderersPerApp(t *testing.T) {
	out := "1 0 100 /Applications/Google Chrome.app/Contents/MacOS/Google Chrome\n" +
		"2 1 200 /Applications/Google Chrome.app/Contents/Frameworks/x/Google Chrome Helper (Renderer).app/Contents/MacOS/Google Chrome Helper (Renderer) --type=renderer --x\n" +
		"3 1 300 /Applications/Google Chrome.app/Contents/Frameworks/x/Google Chrome Helper.app/Contents/MacOS/Google Chrome Helper --type=utility\n" +
		"4 0 50 /Applications/ego lite.app/Contents/MacOS/ego lite\n" +
		"5 4 60 /Applications/ego lite.app/Contents/Frameworks/ego Helper (Renderer).app/Contents/MacOS/ego Helper (Renderer) --type=renderer\n" +
		"6 4 60 /Applications/ego lite.app/Contents/Frameworks/ego Helper (Renderer).app/Contents/MacOS/ego Helper (Renderer) --type=renderer\n" +
		"7 0 10 /usr/bin/zsh\n"
	b := sumBrowsers(out)
	if len(b) != 2 {
		t.Fatalf("%+v", b)
	}
	if b[0].Name != "Chrome" || b[0].Tabs != 1 || b[0].Processes != 3 || b[0].Bytes != 600*1024 {
		t.Fatalf("chrome %+v", b[0])
	}
	if b[1].Name != "ego" || b[1].Tabs != 2 || b[1].Processes != 3 {
		t.Fatalf("ego %+v", b[1])
	}
	if !strings.Contains(out, "ego lite") {
		t.Fatal("fixture")
	}
}
