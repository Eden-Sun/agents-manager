package schedcore

import (
	"strings"
	"time"
)

var Vars = []string{"time", "date", "weekday", "name", "slot"}

var zhWeekdays = [7]string{"一", "二", "三", "四", "五", "六", "日"}

type Ctx struct {
	Time    string
	Date    string
	Weekday string
	Name    string
	Slot    string
}

func NewCtx(loc *time.Location, when time.Time, name, slot string) Ctx {
	local := when.In(loc)
	return Ctx{
		Time:    local.Format("15:04"),
		Date:    local.Format("2006-01-02"),
		Weekday: zhWeekdays[mondayIndex(local)],
		Name:    name,
		Slot:    slot,
	}
}

func (c Ctx) get(key string) (string, bool) {
	switch key {
	case "time":
		return c.Time, true
	case "date":
		return c.Date, true
	case "weekday":
		return c.Weekday, true
	case "name":
		return c.Name, true
	case "slot":
		return c.Slot, true
	default:
		return "", false
	}
}

func Expand(tpl string, ctx Ctx) string {
	var out strings.Builder
	rest := tpl
	for {
		start := strings.Index(rest, "{{")
		if start < 0 {
			break
		}
		out.WriteString(rest[:start])
		after := rest[start+2:]
		end := strings.Index(after, "}}")
		if end < 0 {
			out.WriteString(rest[start:])
			return out.String()
		}
		key := after[:end]
		if v, ok := ctx.get(key); ok {
			out.WriteString(v)
		} else {
			out.WriteString("{{" + key + "}}")
		}
		rest = after[end+2:]
	}
	out.WriteString(rest)
	return out.String()
}
