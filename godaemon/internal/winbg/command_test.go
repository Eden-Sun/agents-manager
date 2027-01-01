package winbg

import "testing"

func TestCommandQuotesPaths(t *testing.T) {
	exe := `C:\Program Files\工具\agents-managerd.exe`
	if got, want := Command(exe, `C:\d\am`, `C:\d\am`), `"C:\Program Files\工具\agents-managerd.exe" start --at-sign-in`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if got := commandExe(Command(exe, `D:\my data\`, `C:\d\am`)); got != exe {
		t.Fatalf("exe read back as %s", got)
	}
	if got := Command(exe, `D:\my data\`, `C:\d\am`); got != `"`+exe+`" start --at-sign-in --data-dir "D:\my data"` {
		t.Fatalf("got %s", got)
	}
}

func TestJudgeAutostart(t *testing.T) {
	want := `"C:\new\a.exe" start --at-sign-in`
	gone := func(string) bool { return false }
	here := func(string) bool { return true }
	if got := judge("", false, want, here); got.State != AutostartOff || got.Path != "" {
		t.Fatalf("absent: %+v", got)
	}
	if got := judge(`"c:\NEW\a.exe" start --at-sign-in`, true, want, here); got.State != AutostartOn {
		t.Fatalf("same path: %+v", got)
	}
	got := judge(`"C:\old\a.exe" start --at-sign-in`, true, want, gone)
	if got.State != AutostartStale || got.Path != `C:\old\a.exe` || got.PathExists {
		t.Fatalf("moved: %+v", got)
	}
}
