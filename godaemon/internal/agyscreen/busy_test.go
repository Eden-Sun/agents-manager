package agyscreen

import "testing"

func TestBusyScreensFromTheRustSuite(t *testing.T) {
	for _, c := range []struct {
		name, screen string
		busy         bool
	}{
		{"BUSY_FG", `● Edited 1 file (a.rs)
○ Running (wait-log.py --timeout 540 · 12s)
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
  Gemini 3.8 Flash · high
`, true},
		{"BUSY_BG", `  正在等待。
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
● [09:18:37] check.sh changed running
esc to cancel      Gemini 3.8 Flash · high · 1 task(s) · /tasks
`, true},
		{"IDLE_QUOTE", `  我看到輸出裡有 ○ Running (x) 與 Running 字樣，已完成。
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
  Gemini 3.8 Flash · high · 1 task(s) · /tasks
`, false},
		{"IDLE_AFTER_RUNNING", `○ Running (wait-log.py · 12s)
  做完了，結果如下。
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
  Gemini 3.8 Flash · high
`, false},
		{"STEPS_RUNNING_156", `● Edited 1 file (a.rs)
  我先讀規格，再改解析器。
3/9 steps · 1 skipped
  ✓ Read the spec
  ✓ Write the parser
> 3. Run the tests
  4. [ ] Update docs
  ⋮ 1 earlier
  [ ] Write the changelog
  ⋮ 2 more
Running command... 18s
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
  Gemini 3.8 Flash · high
`, true},
		{"THINKING_156", `  我來看看檔案。
Thinking... 12s
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
  Gemini 3.8 Flash · high
`, true},
		{"STEPS_INTERRUPTED_156", `3/9 steps
  ✓ Read the spec
● Interrupted
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
? for shortcuts                                              Gemini 3.8 Flash · high
`, false},
		{"STEPS_INTERRUPTED_FOOTER_156", `3/9 steps
  ✓ Read the spec
  ▸ Run the tests
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
Interrupted                                                  Gemini 3.8 Flash · high
`, false},
		{"STEPS_DONE_156", `● Edited 1 file (a.rs)
  做完了，結果如下。
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
? for shortcuts                                              Gemini 3.8 Flash · high
`, false},
		{"QUOTED_156", `  我看到畫面上寫著「Thinking... 12s」與「2/5 steps」，之後就結束了。
  這段是引文，不是進度。
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
? for shortcuts                                              Gemini 3.8 Flash · high
`, false},
		{"QUOTED_TIMER_LINE_156", `  Thinking... 12s
  上面那行只是我在抄寫。
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
? for shortcuts                                              Gemini 3.8 Flash · high
`, false},
		{"no composer", `no composer here
○ Running (x)
`, false},
		{"all steps done", `● Edited 1 file (a.rs)
3/3 steps
  ✓ a
  ✓ b
  ✓ c
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
`, false},
		{"teardown footer", `● Edited 1 file (src/lib.rs)
○ Running (cargo test · 5s)
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
Interrupted · esc to cancel      Gemini 3.8 Flash · high
`, true},
		{"teardown above", `● Edited 1 file (src/lib.rs)
○ Running (cargo test · 5s)
Interrupted
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
esc to cancel      Gemini 3.8 Flash · high
`, true},
		{"idle footer", `● Edited 1 file (src/lib.rs)
○ Running (cargo test · 5s)
────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────
Interrupted                                                  Gemini 3.8 Flash · high
`, false},
	} {
		if got := IsBusy(c.screen); got != c.busy {
			t.Errorf("%s: IsBusy = %v", c.name, got)
		}
	}
}
