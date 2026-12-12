package delivery

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type museScreenFake struct {
	screen     string
	afterSend  string
	afterEnter string
	sent       []string
	keys       []string
	events     *[]string
}

func (f *museScreenFake) ReadStyled(context.Context, string, string, uint32) (string, error) {
	return f.screen, nil
}
func (f *museScreenFake) PaneSize(context.Context, string) (uint32, bool, error) { return 80, true, nil }
func (f *museScreenFake) AgentSessionBound(context.Context, string) bool         { return true }
func (f *museScreenFake) SendText(_ context.Context, _, text string) error {
	f.sent = append(f.sent, text)
	if f.events != nil {
		*f.events = append(*f.events, "sendtext")
	}
	f.screen = f.afterSend
	return nil
}
func (f *museScreenFake) SendKeys(_ context.Context, _ string, keys []string) error {
	f.keys = append(f.keys, strings.Join(keys, " "))
	if f.events != nil {
		*f.events = append(*f.events, "key:"+strings.Join(keys, " "))
	}
	if keys[0] == "Enter" {
		f.screen = f.afterEnter
	}
	return nil
}
func (f *museScreenFake) WaitForOutput(context.Context, string, string, uint32, string, time.Duration) (bool, error) {
	return false, nil
}
func (f *museScreenFake) ViewportRows(context.Context, string) (*uint32, error) { return nil, nil }
func (f *museScreenFake) Prompt(context.Context, string, string, time.Duration) error {
	return nil
}
func (f *museScreenFake) Current(context.Context) bool { return true }

var museRule80 = strings.Repeat("─", 80)

func museIdleScreen() string {
	return "◆ Muse Code\n\n" + museRule80 + "\n❯ Type @ to search and insert workspace file paths\n" + museRule80 + "\n  muse-ember-1.1 · low\n"
}

func museEchoScreen(firstLine string) string {
	return "❯ " + firstLine + "\n" + museRule80 + "\n❯ Type @ to search and insert workspace file paths\n" + museRule80 + "\n  muse-ember-1.1 · low\n"
}

func museWrapSent() string {
	var b strings.Builder
	for i := 1; i <= 13; i++ {
		b.WriteString("dispatch line " + twoDigit(i) + " of the long repro paste\n")
	}
	b.WriteString(strings.Repeat("=", 220) + "\n")
	phrase := "這是一行很長的中文文字用來測試折行之後是否仍然縮排兩格繼續延伸到下一列去"
	for range 16 {
		b.WriteString(phrase + phrase + "\n")
	}
	b.WriteString("中間有 tab\t在這裡\t之後還有字 tail-tab-check-line\n警告 ⚠️ 這一行含變體符號 tail-warning-check-line\n")
	for i := 33; i <= 65; i++ {
		b.WriteString("dispatch line " + twoDigit(i) + " of the long repro paste\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func twoDigit(i int) string {
	if i < 10 {
		return "0" + string(rune('0'+i))
	}
	return string(rune('0'+i/10)) + string(rune('0'+i%10))
}

func deliverMuse(t *testing.T, f *museScreenFake, text string) Delivered {
	t.Helper()
	d, err := sendServices(&fakeLate{}).DeliverPrompt(context.Background(), f, runWithPane(), db.Bot{Kind: "muse"}, text, true, false)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestMuseLongDraftTailMatchPressesEnter(t *testing.T) {
	fixture, err := os.ReadFile("../../composer/testdata/muse-1.4.28-draft-tall-wrap.txt")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		sent string
		screen string
	}{
		{"tall wrap fixture with tab and long equals run", museWrapSent(), string(fixture)},
		{"tab rendered as spaces and variation selector dropped", "earlier rows\nfirst visible row has\tspaces here and ⚠️ symbol\ntail row ends here", museRule80 + "\n  first visible row has   spaces here and ⚠ symbol\n  tail row ends here\n" + museRule80 + "\n  muse-ember-1.1 · low\n"},
		{"long equals run wrapped across rows", "before\n" + strings.Repeat("=", 220) + "\ntail row", museRule80 + "\n  " + strings.Repeat("=", 113) + "\n  " + strings.Repeat("=", 107) + "\n  tail row\n" + museRule80 + "\n  muse-ember-1.1 · low\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			first := c.sent
			if i := strings.IndexByte(first, '\n'); i >= 0 {
				first = first[:i]
			}
			f := &museScreenFake{screen: museIdleScreen(), afterSend: c.screen, afterEnter: museEchoScreen(first)}
			d := deliverMuse(t, f, c.sent)
			if d.Reason == "composer_unreadable" {
				t.Fatalf("visible tail matches the sent tail, must not refuse: %+v", d)
			}
			if len(f.keys) == 0 || f.keys[0] != "Enter" {
				t.Fatalf("must press Enter on the real send path, keys=%v result=%+v", f.keys, d)
			}
		})
	}
}

func TestMuseLongDraftTailMismatchNeverPressesEnter(t *testing.T) {
	fixture, err := os.ReadFile("../../composer/testdata/muse-1.4.28-draft-tall-wrap.txt")
	if err != nil {
		t.Fatal(err)
	}
	changedTail := strings.Replace(museWrapSent(), "dispatch line 65 of the long repro paste", "dispatch line sixty-five of the long repro paste", 1)
	cases := []struct {
		name   string
		sent   string
		screen string
	}{
		{"visible tail is not the sent tail", changedTail, string(fixture)},
		{"last visible row differs from the sent text", "before\n" + strings.Repeat("=", 220) + "\ntail row", museRule80 + "\n  " + strings.Repeat("=", 113) + "\n  " + strings.Repeat("=", 107) + "\n  different tail row\n" + museRule80 + "\n  muse-ember-1.1 · low\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &museScreenFake{screen: museIdleScreen(), afterSend: c.screen, afterEnter: museEchoScreen("should never be echoed")}
			d := deliverMuse(t, f, c.sent)
			eq(t, d, Delivered{Kind: Unproven, Reason: "composer_unreadable"}, "reported not sent")
			for _, k := range f.keys {
				if strings.Contains(k, "Enter") || strings.Contains(k, "ctrl+c") {
					t.Fatalf("must not press Enter or clear the draft, keys=%v", f.keys)
				}
			}
			if f.screen != c.screen {
				t.Fatalf("the user's draft text must be left in place")
			}
		})
	}
}
