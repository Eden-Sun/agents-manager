package rewind

import (
	"context"
	"testing"

	rw "github.com/Eden-Sun/agents-manager/godaemon/internal/rewind"
)

func newAgyEnv(t *testing.T, injectHooks int) *env {
	t.Helper()
	e := newEnv(t)
	e.exec("UPDATE bots SET kind = 'agy', inject_hooks = ? WHERE id = ?", injectHooks, e.bot)
	return e
}

func (e *env) isRewound(id string) bool {
	return e.scalar("SELECT rewound_at FROM messages WHERE id = ?", id) != ""
}

func agyHasKey(a *fakeAgy, key string) bool {
	for _, k := range a.Log() {
		if k == key {
			return true
		}
	}
	return false
}

func TestAgyRewindsToTheMiddleAndMarksOnlyThatMessageAndLaterOnes(t *testing.T) {
	e := newAgyEnv(t, 1)
	session := "S1"
	e.startRun(&session)
	a := e.say(nil, "first sentence")
	b := e.say(nil, "middle sentence")
	c := e.say(nil, "last sentence")
	agy := newFakeAgy([]string{"first sentence", "middle sentence", "last sentence"}, "")

	out, err := e.runner.Rewind(context.Background(), e.bot, b, agy, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Hidden != 2 {
		t.Fatalf("hidden = %d", out.Hidden)
	}
	if e.isRewound(a) || !e.isRewound(b) || !e.isRewound(c) {
		t.Fatal("only the middle and later messages should be rewound")
	}
	if agy.Composer() != "" {
		t.Fatalf("composer = %q", agy.Composer())
	}
	if !agyHasKey(agy, "Enter") {
		t.Fatal("Enter should be pressed")
	}
	if agyHasKey(agy, "ctrl+c") {
		t.Fatal("agy must never receive ctrl+c")
	}
}

func TestAnImportedAgyIsRefusedBeforeAnyKeyIsSent(t *testing.T) {
	e := newAgyEnv(t, 0)
	session := "S1"
	e.startRun(&session)
	m := e.say(nil, "only sentence")
	agy := newFakeAgy([]string{"only sentence"}, "")

	_, err := e.runner.Rewind(context.Background(), e.bot, m, agy, nil)
	if reasonOf(t, err) != "unsupported_kind" {
		t.Fatalf("err = %v", err)
	}
	if len(agy.Log()) != 0 {
		t.Fatal("no key should be sent")
	}
}

func TestTheSameSentenceSaidInAnEarlierSessionDoesNotBlockTheRewind(t *testing.T) {
	e := newAgyEnv(t, 1)
	session := "S1"
	e.startRun(&session)
	old := "S0"
	e.say(&old, "進度")
	e.say(nil, "在做什麼")
	now := e.say(nil, "進度")
	agy := newFakeAgy([]string{"在做什麼", "進度"}, "")

	out, err := e.runner.Rewind(context.Background(), e.bot, now, agy, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Hidden != 1 || !e.isRewound(now) {
		t.Fatalf("out = %+v", out)
	}
}

func TestATargetFromAnEarlierSessionIsRefusedWithoutAKey(t *testing.T) {
	e := newAgyEnv(t, 1)
	session := "S1"
	e.startRun(&session)
	oldSession := "S0"
	old := e.say(&oldSession, "來自前一段")
	e.say(nil, "這段的話")
	agy := newFakeAgy([]string{"這段的話"}, "")

	_, err := e.runner.Rewind(context.Background(), e.bot, old, agy, nil)
	if reasonOf(t, err) != string(rw.NotInMenu) {
		t.Fatalf("err = %v", err)
	}
	if len(agy.Log()) != 0 {
		t.Fatal("no key should be sent")
	}
	if e.isRewound(old) {
		t.Fatal("must not be marked")
	}
}

func TestARunWithoutASessionIDIsRefusedWithoutAKey(t *testing.T) {
	e := newAgyEnv(t, 1)
	e.startRun(nil)
	m := e.say(nil, "some sentence")
	agy := newFakeAgy([]string{"some sentence"}, "")

	_, err := e.runner.Rewind(context.Background(), e.bot, m, agy, nil)
	if reasonOf(t, err) != string(rw.NotInMenu) {
		t.Fatalf("err = %v", err)
	}
	if len(agy.Log()) != 0 {
		t.Fatal("no key should be sent")
	}
}

func TestTheFirstMessageOfTheSessionIsRefusedAsFirstMessageWithoutEnter(t *testing.T) {
	e := newAgyEnv(t, 1)
	session := "S1"
	e.startRun(&session)
	first := e.say(nil, "opening line")
	e.say(nil, "follow up")
	agy := newFakeAgy([]string{"opening line", "follow up"}, "")

	_, err := e.runner.Rewind(context.Background(), e.bot, first, agy, nil)
	if reasonOf(t, err) != string(rw.FirstMessage) {
		t.Fatalf("err = %v", err)
	}
	if agyHasKey(agy, "Enter") {
		t.Fatal("Enter must not be pressed")
	}
	if e.isRewound(first) {
		t.Fatal("must not be marked")
	}
}

func TestAnAttachmentMessageIsCountedByItsBodyNextToAPlainOneAndRewoundWithItsPath(t *testing.T) {
	e := newAgyEnv(t, 1)
	session := "S1"
	e.startRun(&session)
	body := "look at this, then reply only: done"
	plain := e.say(nil, body)
	delivered := body + "\n\n附加圖片（請讀取這個檔案來查看）：\n/tmp/proof.png"
	attached := e.say(&session, delivered)
	e.exec("UPDATE messages SET content = ? WHERE id = ?", body, attached)
	agy := newFakeAgy([]string{body, delivered}, "")

	out, err := e.runner.Rewind(context.Background(), e.bot, attached, agy, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Hidden != 1 {
		t.Fatalf("hidden = %d", out.Hidden)
	}
	if e.isRewound(plain) {
		t.Fatal("the plain message before must not be rewound")
	}
	if !e.isRewound(attached) {
		t.Fatal("the attachment message must be rewound")
	}
	if agy.Composer() != "" {
		t.Fatalf("composer = %q", agy.Composer())
	}
}
