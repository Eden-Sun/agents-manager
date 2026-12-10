package identityfence

import (
	"testing"
	"time"
)

func sp(s string) *string { return &s }

func done(f func()) <-chan struct{} {
	ch := make(chan struct{})
	go func() { f(); close(ch) }()
	return ch
}

func finishes(ch <-chan struct{}, within time.Duration) bool {
	select {
	case <-ch:
		return true
	case <-time.After(within):
		return false
	}
}

func TestTheFenceIsPerHostKindIdentityAndSkipsTheDefaultAccount(t *testing.T) {
	release := Exclusive(localHost, "claude", "fence-c1")
	defer release()
	for name, f := range map[string]func(){
		"不同身份":    func() { Admit(localHost, "claude", sp("fence-c2"))() },
		"不同 host": func() { Admit("mac_builder", "claude", sp("fence-c1"))() },
		"不同 kind": func() { Admit(localHost, "codex", sp("fence-c1"))() },
	} {
		if !finishes(done(f), time.Second) {
			t.Fatalf("%s 不可以被擋", name)
		}
	}
	if Admit(localHost, "claude", nil) != nil || Admit(localHost, "claude", sp("  ")) != nil {
		t.Fatal("預設帳號（含空白）不進 fence")
	}
	if !finishes(done(func() { Admit("  ", "claude", sp(" fence-c3 "))() }), time.Second) {
		t.Fatal("空白 host 視為本機、身份去空白")
	}
}

func TestAnAdmittedWriterWaitsForAnInFlightDeleteAndViceVersa(t *testing.T) {
	release := Exclusive(localHost, "claude", "fence-d1")
	admitted := done(func() { Admit("", "claude", sp("fence-d1"))() })
	if finishes(admitted, 100*time.Millisecond) {
		t.Fatal("刪除持有 exclusive 時寫入方要等（空白 host＝本機）")
	}
	release()
	if !finishes(admitted, time.Second) {
		t.Fatal("刪除完成後寫入方放行")
	}
	unadmit := Admit(localHost, "claude", sp("fence-d1"))
	deleted := done(func() { Exclusive(localHost, "claude", "fence-d1")() })
	if finishes(deleted, 100*time.Millisecond) {
		t.Fatal("寫入方持有 admit 時刪除要等")
	}
	unadmit()
	unadmit()
	if !finishes(deleted, time.Second) {
		t.Fatal("寫入提交後刪除拿到鎖；重複釋放不出錯")
	}
}

func TestTheFenceKeyIgnoresSurroundingBlanksOnBothSides(t *testing.T) {
	release := Exclusive(" local ", "claude", " fence-t1 ")
	for name, f := range map[string]func(){
		"乾淨的鍵":    func() { Admit(localHost, "claude", sp("fence-t1"))() },
		"空白 host": func() { Admit("", "claude", sp("fence-t1 "))() },
		"身份前導空白":  func() { Admit("local ", "claude", sp(" fence-t1"))() },
	} {
		if finishes(done(f), 100*time.Millisecond) {
			t.Fatalf("%s：\" cc1\" 與 \"cc1\" 是同一把鎖，刪除持有時要等", name)
		}
	}
	release()
	unadmit := Admit(localHost, "claude", sp(" fence-t2"))
	if finishes(done(func() { Exclusive(" ", "claude", "fence-t2 ")() }), 100*time.Millisecond) {
		t.Fatal("刪除端的鍵一樣去空白")
	}
	unadmit()
}
