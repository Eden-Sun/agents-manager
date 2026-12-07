package quota

import (
	"testing"
	"time"
)

func TestAPaneWindowIsUsedOnlyWhenItBelongsToTheCurrentWindow(t *testing.T) {
	now := clock()
	h := func(n int) time.Duration { return time.Duration(n) * time.Hour }
	length := h(5)
	cur := winAt(20, now.Add(h(4)))
	ptrT := func(x time.Time) *time.Time { return &x }
	bare := &Window{UsedPct: 20}
	ended := winAt(90, now.Add(-h(1)))

	equal(t, PaneWindowUsed(ptrF(5), cur, length, ptrT(now), SightingChanged, now), ptrF(5), "畫面變了、窗還在：用畫面的數字")
	equal(t, PaneWindowUsed(ptrF(30), cur, length, ptrT(now), SightingSame, now), ptrF(30), "畫面同一張、窗還在")
	equal(t, PaneWindowUsed(ptrF(10), cur, length, ptrT(now), SightingSame, now), (*float64)(nil), "同一張畫面、沒變：不採用")
	equal(t, PaneWindowUsed(ptrF(90), cur, length, ptrT(now.Add(-h(2))), SightingNew, now), (*float64)(nil), "初次看到的舊畫面：不採用")
	equal(t, PaneWindowUsed(ptrF(3), ended, length, ptrT(now.Add(-h(2))), SightingSame, now), (*float64)(nil), "畫面早於已結束的窗：不採用")
	equal(t, PaneWindowUsed(ptrF(3), ended, length, ptrT(now.Add(-30*time.Minute)), SightingSame, now), ptrF(3), "畫面晚於窗的結束時間：採用")
	equal(t, PaneWindowUsed(ptrF(7), bare, length, ptrT(now), SightingNew, now), ptrF(7), "沒有重置時間的窗、初次看到：採用")
	equal(t, PaneWindowUsed(ptrF(7), bare, length, ptrT(now), SightingSame, now), (*float64)(nil), "沒有重置時間的窗、同一張：不採用")
	equal(t, PaneWindowUsed(nil, cur, length, ptrT(now), SightingChanged, now), (*float64)(nil), "畫面沒有數字：不採用")
}
