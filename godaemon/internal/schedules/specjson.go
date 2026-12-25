package schedules

import (
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type slotJSON struct {
	Time  string  `json:"time"`
	Label string  `json:"label"`
	Until *string `json:"until,omitempty"`
}

type onceJSON struct {
	Mode string `json:"mode"`
	At   string `json:"at"`
}

type intervalJSON struct {
	Mode      string `json:"mode"`
	EverySecs int64  `json:"every_secs"`
	Anchor    string `json:"anchor"`
}

type dailyJSON struct {
	Mode     string     `json:"mode"`
	Time     string     `json:"time"`
	Slots    []slotJSON `json:"slots"`
	Holidays string     `json:"holidays,omitempty"`
}

type weeklyJSON struct {
	Mode     string     `json:"mode"`
	Time     string     `json:"time"`
	Weekdays []uint8    `json:"weekdays"`
	Slots    []slotJSON `json:"slots"`
	Holidays string     `json:"holidays,omitempty"`
}

func slotsJSON(in []schedcore.Slot) []slotJSON {
	out := make([]slotJSON, 0, len(in))
	for _, s := range in {
		out = append(out, slotJSON{Time: s.Time, Label: s.Label, Until: s.Until})
	}
	return out
}

func anchorText(t time.Time) string {
	t = t.UTC()
	n := t.Nanosecond()
	frac := ""
	switch {
	case n == 0:
	case n%1_000_000 == 0:
		frac = fmt.Sprintf(".%03d", n/1_000_000)
	case n%1_000 == 0:
		frac = fmt.Sprintf(".%06d", n/1_000)
	default:
		frac = fmt.Sprintf(".%09d", n)
	}
	return t.Format("2006-01-02T15:04:05") + frac + "Z"
}

func encodeSpec(s schedcore.Spec) (string, error) {
	var v any
	switch s.Mode {
	case "once":
		v = onceJSON{Mode: s.Mode, At: s.At}
	case "interval":
		if s.Anchor == nil {
			return "", fmt.Errorf("interval 排程缺 anchor")
		}
		v = intervalJSON{Mode: s.Mode, EverySecs: s.EverySecs, Anchor: anchorText(*s.Anchor)}
	case "daily":
		v = dailyJSON{Mode: s.Mode, Time: s.Time, Slots: slotsJSON(s.Slots), Holidays: s.Holidays}
	case "weekly":
		wd := s.Weekdays
		if wd == nil {
			wd = []uint8{}
		}
		v = weeklyJSON{Mode: s.Mode, Time: s.Time, Weekdays: wd, Slots: slotsJSON(s.Slots), Holidays: s.Holidays}
	default:
		return "", fmt.Errorf("未知的排程模式：%q", s.Mode)
	}
	return serdejson.MarshalString(v)
}
