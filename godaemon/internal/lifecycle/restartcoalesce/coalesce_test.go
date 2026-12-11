package restartcoalesce

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func newObserved() (*Table, chan string) {
	t := New()
	waits := make(chan string, 8)
	t.waiting = func(bot string) { waits <- bot }
	return t, waits
}

func admitAsync(t *Table, bot, key string) chan *string {
	ch := make(chan *string, 1)
	go func() {
		j, _ := t.Admit(bot, key)
		ch <- j
	}()
	return ch
}

func notDone(t *testing.T, ch chan *string, msg string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal(msg)
	default:
	}
}

func ptr(s string) *string { return &s }

func TestASecondRequestWaitsForTheFirstAndSharesItsRun(t *testing.T) {
	tb, waits := newObserved()
	j, finish := tb.Admit("b", "k")
	if j != nil || finish == nil {
		t.Fatal("第一個自己做")
	}
	w := admitAsync(tb, "b", "k")
	if <-waits != "b" {
		t.Fatal("等的是同一顆")
	}
	notDone(t, w, "領頭的還沒做完，後來的等著")
	finish(ptr("run-1"))
	if r := <-w; r == nil || *r != "run-1" {
		t.Fatal("不該再做一次")
	}
}

func TestARequestAfterTheRestartFinishedIsANewRestart(t *testing.T) {
	tb := New()
	_, finish := tb.Admit("b", "k")
	finish(ptr("run-1"))
	if j, f := tb.Admit("b", "k"); j != nil || f == nil {
		t.Fatal("已經做完：不合併")
	}
}

func TestADifferentKindOfRestartOrAnotherBotIsNotCoalesced(t *testing.T) {
	tb := New()
	_, f1 := tb.Admit("a", "plain")
	if j, _ := tb.Admit("a", "fresh"); j != nil {
		t.Fatal("種類不同＝另一件事")
	}
	if j, _ := tb.Admit("other", "plain"); j != nil {
		t.Fatal("別顆 bot 互不相干")
	}
	f1(ptr("run-1"))
}

func TestWhenTheLeaderFailsTheWaiterTriesForItself(t *testing.T) {
	tb, waits := newObserved()
	_, finish := tb.Admit("b", "k")
	type adm struct {
		j *string
		f func(*string)
	}
	w := make(chan adm, 1)
	go func() {
		j, f := tb.Admit("b", "k")
		w <- adm{j, f}
	}()
	<-waits
	finish(nil)
	r := <-w
	if r.j != nil || r.f == nil {
		t.Fatal("領頭的失敗：等著的自己重試，不假裝成功")
	}
	third := admitAsync(tb, "b", "k")
	<-waits
	r.f(ptr("run-2"))
	if j := <-third; j == nil || *j != "run-2" {
		t.Fatal("重試的那個成了新的領頭，後來的要合併到它")
	}
}

func TestAStaleLeaderFinishingDoesNotClearTheNewerSlot(t *testing.T) {
	tb, waits := newObserved()
	_, f1 := tb.Admit("b", "plain")
	_, f2 := tb.Admit("b", "fresh")
	f1(nil)
	w := admitAsync(tb, "b", "fresh")
	<-waits
	notDone(t, w, "舊領頭收尾不能動新的格子")
	f2(ptr("run-2"))
	if r := <-w; r == nil || *r != "run-2" {
		t.Fatal("要合併到新的那個")
	}
}

func TestFinishingTwiceKeepsTheFirstOutcome(t *testing.T) {
	tb, waits := newObserved()
	_, finish := tb.Admit("b", "k")
	w := admitAsync(tb, "b", "k")
	<-waits
	finish(ptr("run-1"))
	finish(nil)
	if r := <-w; r == nil || *r != "run-1" {
		t.Fatal("第二次收尾不能蓋掉結果或重複 close")
	}
}

func TestKeyDistinguishesOptionsByValueNotPointer(t *testing.T) {
	a, b := ptr("s1"), ptr("s1")
	if Key(ports.StartOpts{ResumeSession: a}) != Key(ports.StartOpts{ResumeSession: b}) {
		t.Fatal("同值不同指標要同一個 key")
	}
	if Key(ports.StartOpts{ResumeNative: true}) == Key(ports.StartOpts{}) {
		t.Fatal("種類不同 key 要不同")
	}
	if Key(ports.StartOpts{ResumeSession: ptr("s1")}) == Key(ports.StartOpts{ResumeSession: ptr("s2")}) {
		t.Fatal("session 不同 key 要不同")
	}
}

func TestAdmitRestartKeysByOptions(t *testing.T) {
	tb := New()
	_, f := tb.AdmitRestart("b", ports.StartOpts{ResumeSession: ptr("s")})
	if j, _ := tb.AdmitRestart("b", ports.StartOpts{}); j != nil {
		t.Fatal("選項不同不合併")
	}
	f(ptr("r"))
}

func mustLead(t *testing.T, tb *Table, waits chan string, admit func() (*string, func(*string)), msg string) {
	t.Helper()
	type res struct {
		j *string
		f func(*string)
	}
	ch := make(chan res, 1)
	go func() {
		j, f := admit()
		ch <- res{j, f}
	}()
	select {
	case <-waits:
		t.Fatal(msg)
	case r := <-ch:
		if r.j != nil || r.f == nil {
			t.Fatal(msg)
		}
		r.f(ptr("own"))
	}
}

func TestTheSameKindOfRestartOnAnotherBotIsNotCoalesced(t *testing.T) {
	tb, waits := newObserved()
	_, f := tb.Admit("a", "k")
	t.Cleanup(func() { f(ptr("run-a")) })
	mustLead(t, tb, waits, func() (*string, func(*string)) { return tb.Admit("b", "k") }, "別顆 bot 同種重啟各做各的")
}

func TestAdmitRestartOnAnotherBotWithTheSameOptionsIsNotCoalesced(t *testing.T) {
	tb, waits := newObserved()
	opts := ports.StartOpts{ResumeNative: true}
	_, f := tb.AdmitRestart("a", opts)
	t.Cleanup(func() { f(ptr("run-a")) })
	mustLead(t, tb, waits, func() (*string, func(*string)) { return tb.AdmitRestart("b", opts) }, "別顆 bot 同選項各做各的")
}

func TestRestartsDifferingOnlyInExpectedRunOrForkSessionAreNotCoalesced(t *testing.T) {
	for name, pair := range map[string][2]ports.StartOpts{
		"expected_restart_run": {{ResumeRequired: true, ExpectedRestartRun: ptr("r1")}, {ResumeRequired: true, ExpectedRestartRun: ptr("r2")}},
		"fork_session":         {{ForkSession: ptr("s1")}, {ForkSession: ptr("s2")}},
	} {
		t.Run(name, func(t *testing.T) {
			tb, waits := newObserved()
			_, f := tb.AdmitRestart("b", pair[0])
			t.Cleanup(func() { f(ptr("run-1")) })
			mustLead(t, tb, waits, func() (*string, func(*string)) { return tb.AdmitRestart("b", pair[1]) }, "只差 "+name+" 是另一件事，不合併")
		})
	}
}
