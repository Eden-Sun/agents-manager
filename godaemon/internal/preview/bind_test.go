package preview

import (
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestOnlyFrameworksWithAKnownFlagGetOne(t *testing.T) {
	if PinDevCommand("bun run dev", "vite") != "bun run dev -- --host 127.0.0.1" || PinDevCommand("bun run dev", "next") != "bun run dev -- -H 127.0.0.1" {
		t.Fatal()
	}
	for _, k := range []string{"astro", "webpack", "unknown", "bun", ""} {
		if PinDevCommand("bun run dev", k) != "bun run dev" {
			t.Errorf("%s 沒把握就不要猜旗標", k)
		}
	}
}

func TestLoopbackAddressesAreRecognisedAndEverythingElseIsNot(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "127.1.2.3", "[::1]", "::1", "localhost"} {
		if !IsLoopback(a) {
			t.Errorf("%s 是 loopback", a)
		}
	}
	for _, a := range []string{"*", "0.0.0.0", "[::]", "::", "192.168.1.9", "fe80::1%en0", "", "garbage", "::ffff:127.0.0.1"} {
		if IsLoopback(a) {
			t.Errorf("%s 不能當成只有本機連得到", a)
		}
	}
}

func TestListenersAreParsedWithTheirAddresses(t *testing.T) {
	got := ParseListeners("p123\nn127.0.0.1:5180\nn[::1]:5180\np456\nn*:3000\nf7\nnnot-a-socket\n")
	want := []Listener{{"127.0.0.1", 5180}, {"[::1]", 5180}, {"*", 3000}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestASingleNonLoopbackListenerIsEnoughToBeExposed(t *testing.T) {
	if _, ok := ExposedAddr([]Listener{{"127.0.0.1", 5180}, {"[::1]", 5180}}); ok {
		t.Fatal()
	}
	if _, ok := ExposedAddr(nil); ok {
		t.Fatal("沒在 listen 不算違規")
	}
	if a, _ := ExposedAddr([]Listener{{"127.0.0.1", 5180}, {"*", 5180}}); a != "*" {
		t.Fatal(a)
	}
	if a, _ := ExposedAddr([]Listener{{"192.168.1.9", 3000}}); a != "192.168.1.9" {
		t.Fatal(a)
	}
}

func rfc(ms int64) string {
	return time.UnixMilli(1_700_000_000_000 + ms).UTC().Format("2006-01-02T15:04:05.999999999Z07:00")
}

func TestARecheckIsDueOnceTheIntervalHasPassed(t *testing.T) {
	r := func(ms int64) *string { s := rfc(ms); return &s }
	if !dueAfter(nil, rfc(0), 60_000) || dueAfter(r(0), rfc(59_999), 60_000) || !dueAfter(r(0), rfc(60_000), 60_000) ||
		!dueAfter(r(0), rfc(120_000), 60_000) || dueAfter(r(60_000), rfc(0), 60_000) {
		t.Fatal()
	}
	for _, bad := range []string{"", "not-a-time", "2026-09-24"} {
		b := bad
		if !dueAfter(&b, rfc(0), 60_000) || !dueAfter(r(0), bad, 60_000) {
			t.Errorf("讀不懂的 %q 當成沒驗過", bad)
		}
	}
}

func TestASlotIsTakenOncePerIntervalAndForgottenWithThePreview(t *testing.T) {
	rc := NewRechecks(0)
	bot := "b-" + db.NewULID()
	if !rc.takeAfter(bot, rfc(0), 60_000) || rc.takeAfter(bot, rfc(0), 60_000) || rc.takeAfter(bot, rfc(59_999), 60_000) ||
		!rc.takeAfter(bot, rfc(60_000), 60_000) || rc.takeAfter(bot, rfc(60_001), 60_000) {
		t.Fatal()
	}
	rc.Forget(bot)
	if !rc.takeAfter(bot, rfc(0), 60_000) {
		t.Fatal("忘掉之後重新開始")
	}
}
