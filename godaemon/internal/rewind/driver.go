package rewind

import (
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

type Pane interface {
	Read() (string, error)
	SendText(text string) error
	SendKeys(keys []string) error
}

type HerdrPane struct {
	Client *herdr.Client
	PaneID string
}

func (p HerdrPane) Read() (string, error) {
	return composer.ReadStyled(p.Client, p.PaneID, "visible", 80)
}

func (p HerdrPane) SendText(text string) error {
	return p.Client.PaneSendText(p.PaneID, text)
}

func (p HerdrPane) SendKeys(keys []string) error {
	return p.Client.PaneSendKeys(p.PaneID, keys)
}

type Timing struct {
	Poll        time.Duration
	TypeSettle  time.Duration
	MenuWait    time.Duration
	StepWait    time.Duration
	ConfirmWait time.Duration
	RestoreWait time.Duration
	ClearWait   time.Duration
	HintWait    time.Duration
}

var DefaultTiming = Timing{
	Poll:        150 * time.Millisecond,
	TypeSettle:  600 * time.Millisecond,
	MenuWait:    5 * time.Second,
	StepWait:    3 * time.Second,
	ConfirmWait: 3 * time.Second,
	RestoreWait: 6 * time.Second,
	ClearWait:   2 * time.Second,
	HintWait:    5 * time.Second,
}

type FailKind string

const (
	UiBusy          FailKind = "rewind_ui_open"
	ComposerBusy    FailKind = "composer_busy"
	MenuNotShown    FailKind = "menu_not_shown"
	NotInMenu       FailKind = "not_in_menu"
	ConfirmNotShown FailKind = "confirm_not_shown"
	TextMismatch    FailKind = "text_mismatch"
	Unconfirmed     FailKind = "rewind_unconfirmed"
	PaneUnavailable FailKind = "pane_unavailable"
	FirstMessage    FailKind = "first_message"
)

type Fail struct {
	Kind   FailKind
	Detail string
}

func (f *Fail) Error() string {
	return fmt.Sprintf("%s: %s", f.Kind, f.Detail)
}

func (f *Fail) Message() string {
	switch f.Kind {
	case UiBusy:
		return "終端裡的倒回選單已經開著（有人正在操作），沒有動它。"
	case ComposerBusy:
		return "終端的輸入列裡已經有字，沒有動它；清掉再倒回。"
	case MenuNotShown:
		return "倒回的選單沒有出來（這版 CLI 可能不支援，或開出來的不是可以安全倒回的那一種），沒有倒回。"
	case NotInMenu:
		return "倒回選單裡找不到這一則（可能在更早的 session，或送出時沒有落地），沒有倒回。"
	case ConfirmNotShown:
		return "選了那一則，確認頁沒有出來，已取消。"
	case TextMismatch:
		return fmt.Sprintf("確認頁上的訊息跟要倒回的那則對不上，已取消、沒有倒回。畫面上是：「%s」", Preview(f.Detail, 80))
	case Unconfirmed:
		return "按下 Restore 之後畫面沒有離開倒回選單，不確定有沒有倒回；請到終端看一下。"
	case PaneUnavailable:
		return "讀不到或打不進終端：" + f.Detail
	case FirstMessage:
		return "這是對話的第一則，agy 倒回到這裡等於開新對話；請直接開新對話。"
	}
	return f.Detail
}

type Done struct {
	PaneCleared bool
}

type Driver struct {
	Pane          Pane
	Timing        Timing
	BeforeRestore func()
}

func failf(kind FailKind, detail string) *Fail {
	return &Fail{Kind: kind, Detail: detail}
}

func (d *Driver) read() (string, *Fail) {
	raw, err := d.Pane.Read()
	if err != nil {
		return "", failf(PaneUnavailable, err.Error())
	}
	return composer.PlainWithoutHints("claude", raw), nil
}

func (d *Driver) keys(keys ...string) *Fail {
	if err := d.Pane.SendKeys(keys); err != nil {
		return failf(PaneUnavailable, err.Error())
	}
	return nil
}

func waitFor[T any](d *Driver, timeout time.Duration, f func(string) (T, bool)) (T, bool, *Fail) {
	var zero T
	deadline := time.Now().Add(timeout)
	for {
		s, fail := d.read()
		if fail != nil {
			return zero, false, fail
		}
		if v, ok := f(s); ok {
			return v, true, nil
		}
		if !time.Now().Before(deadline) {
			return zero, false, nil
		}
		time.Sleep(d.Timing.Poll)
	}
}

func (d *Driver) backOut() {
	for i := 0; i < 3; i++ {
		s, fail := d.read()
		if fail != nil || !InRewindUI(s) {
			return
		}
		_ = d.Pane.SendKeys([]string{"Escape"})
		time.Sleep(maxDuration(d.Timing.TypeSettle, d.Timing.Poll))
	}
	slog.Warn("rewind: the rewind UI would not close after three Esc")
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

func menuChanged(prev string) func(string) (Menu, bool) {
	return func(s string) (Menu, bool) {
		m, ok := ParseMenu(s)
		return m, ok && m.Block != prev
	}
}

func (d *Driver) Drive(target string, skip int) (Done, *Fail) {
	return d.DriveWithIdentity(target, skip, false)
}

func (d *Driver) DriveWithIdentity(target string, skip int, uniqueTarget bool) (Done, *Fail) {
	s, fail := d.read()
	if fail != nil {
		return Done{}, fail
	}
	if InRewindUI(s) {
		return Done{}, failf(UiBusy, "")
	}
	if _, ok := composer.ComposerTextWhole("claude", s); ok {
		return Done{}, failf(ComposerBusy, "")
	}
	if err := d.Pane.SendText("/rewind"); err != nil {
		return Done{}, failf(PaneUnavailable, err.Error())
	}
	time.Sleep(d.Timing.TypeSettle)
	if fail := d.keys("Enter"); fail != nil {
		return Done{}, fail
	}
	menu, ok, fail := waitFor(d, d.Timing.MenuWait, ParseMenu)
	if fail != nil {
		return Done{}, fail
	}
	if !ok {
		s, fail := d.read()
		if fail != nil {
			return Done{}, fail
		}
		if InRewindUI(s) {
			d.backOut()
		} else if _, ok := composer.ComposerTextWhole("claude", s); ok {
			_ = d.Pane.SendKeys([]string{"ctrl+c"})
		}
		return Done{}, failf(MenuNotShown, "")
	}

	scanAll := uniqueTarget && skip == 0 && hasAttachmentTail(target)
	remaining := skip
	foundAt := 0
	found := false
	steps := 0
	candidates := 0
	reachedTop := false
	for i := 0; i < maxSteps; i++ {
		if fail := d.keys("Up"); fail != nil {
			return Done{}, fail
		}
		next, ok, fail := waitFor(d, d.Timing.StepWait, menuChanged(menu.Block))
		if fail != nil {
			return Done{}, fail
		}
		if !ok {
			reachedTop = true
			break
		}
		steps++
		menu = next
		if menu.Selected != nil && EntryMatches(*menu.Selected, target) {
			candidates++
			if !found {
				if remaining == 0 {
					foundAt = steps
					found = true
					if !scanAll {
						break
					}
				} else {
					remaining--
				}
			}
		}
	}
	if !found {
		d.backOut()
		return Done{}, failf(NotInMenu, "")
	}
	for k := foundAt; k < steps; k++ {
		if fail := d.keys("Down"); fail != nil {
			return Done{}, fail
		}
		next, ok, fail := waitFor(d, d.Timing.StepWait, menuChanged(menu.Block))
		if fail != nil {
			return Done{}, fail
		}
		if !ok {
			d.backOut()
			return Done{}, failf(NotInMenu, "")
		}
		menu = next
	}
	unique := scanAll && reachedTop && candidates == 1

	if fail := d.keys("Enter"); fail != nil {
		return Done{}, fail
	}
	_, ok, fail = waitFor(d, d.Timing.ConfirmWait, ParseConfirm)
	if fail != nil {
		return Done{}, fail
	}
	if !ok {
		d.backOut()
		return Done{}, failf(ConfirmNotShown, "")
	}
	if d.BeforeRestore != nil {
		d.BeforeRestore()
	}
	latest, fail := d.read()
	if fail != nil {
		return Done{}, fail
	}
	confirm, ok := ParseConfirm(latest)
	if !ok {
		d.backOut()
		return Done{}, failf(ConfirmNotShown, "")
	}
	if !confirmMatchesWithIdentity(confirm.Quoted, target, unique) {
		d.backOut()
		return Done{}, failf(TextMismatch, strings.Join(confirm.Quoted, "\n"))
	}
	if fail := d.keys("1"); fail != nil {
		return Done{}, fail
	}
	type refill struct {
		text string
		has  bool
	}
	got, ok, fail := waitFor(d, d.Timing.RestoreWait, func(s string) (refill, bool) {
		if InRewindUI(s) {
			return refill{}, false
		}
		t, has := composer.ComposerTextWhole("claude", s)
		return refill{text: t, has: has}, true
	})
	if fail != nil {
		return Done{}, fail
	}
	if !ok {
		return Done{}, failf(Unconfirmed, "")
	}
	cleared, fail := d.clearRefill(got.text, got.has, target)
	if fail != nil {
		return Done{}, fail
	}
	return Done{PaneCleared: cleared}, nil
}

func hasAttachmentTail(target string) bool {
	_, _, _, ok := attachmentTail(target)
	return ok
}

func (d *Driver) clearRefill(text string, has bool, target string) (bool, *Fail) {
	if !has {
		return true, nil
	}
	if !isRefillOf(text, target) {
		slog.Warn("rewind: the composer holds something other than the rewound prompt; leaving it", "composer_present", true, "composer_chars", len([]rune(text)))
		return false, nil
	}
	if fail := d.keys("ctrl+c"); fail != nil {
		return false, fail
	}
	_, cleared, fail := waitFor(d, d.Timing.ClearWait, func(s string) (struct{}, bool) {
		_, has := composer.ComposerTextWhole("claude", s)
		return struct{}{}, !has
	})
	if fail != nil {
		return false, fail
	}
	_, _, fail = waitFor(d, d.Timing.HintWait, func(s string) (struct{}, bool) {
		return struct{}{}, !strings.Contains(s, ctrlCHint)
	})
	if fail != nil {
		return false, fail
	}
	return cleared, nil
}

func isRefillOf(text, target string) bool {
	return Squash(text) != "" && strings.Contains(Squash(target), Squash(text))
}

type Next struct {
	Target string
	Skip   int
}

func (d *Driver) RewindDropped(target string, next *Next) (Done, *Fail) {
	s, fail := d.read()
	if fail != nil {
		return Done{}, fail
	}
	if InRewindUI(s) {
		return Done{}, failf(UiBusy, "")
	}
	t, has := composer.ComposerTextWhole("claude", s)
	cleared, fail := d.clearRefill(t, has, target)
	if fail != nil {
		return Done{}, fail
	}
	switch {
	case next != nil && cleared:
		return d.Drive(next.Target, next.Skip)
	case next != nil:
		return Done{}, failf(ComposerBusy, "")
	case cleared:
		return Done{PaneCleared: true}, nil
	default:
		return Done{}, failf(ComposerBusy, "")
	}
}
