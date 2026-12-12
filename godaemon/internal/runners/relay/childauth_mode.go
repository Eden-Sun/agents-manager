package relay

import "github.com/Eden-Sun/agents-manager/godaemon/internal/ports"

func (d *Deps) ChildAuthProblem() string {
	if d == nil || d.Store == nil || d.Herdr == nil {
		return "child 認證依賴沒接齊"
	}
	if d.Mode != ports.ModeReplay && d.Mode != ports.ModeLive {
		return "child 認證不支援 Mode " + string(d.Mode)
	}
	if m, ok := any(d.Herdr).(ports.ModeMarker); !ok || m.PortMode() != d.Mode {
		return "Herdr 沒有標對應的 PortMode"
	}
	return ""
}
