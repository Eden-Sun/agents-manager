package baseline

import (
	_ "embed"
	"log/slog"
	"sync"
)

//go:generate cp ../../../../ops/host-baseline/baseline.toml assets/baseline.toml
//go:generate cp -R ../../../../ops/host-baseline/templates assets/

//go:embed assets/baseline.toml
var Source string

//go:embed assets/templates/CLAUDE.md
var templateClaudeMD string

//go:embed assets/templates/RTK.md
var templateRTKMD string

//go:embed assets/templates/statusline-command.sh
var templateStatusline string

type Template struct {
	Name    string
	Content string
	Mode    string
}

var Templates = []Template{
	{Name: "CLAUDE.md", Content: templateClaudeMD, Mode: "600"},
	{Name: "RTK.md", Content: templateRTKMD, Mode: "600"},
	{Name: "statusline-command.sh", Content: templateStatusline, Mode: "700"},
}

type shipped struct {
	manifest *Manifest
	values   *Values
	err      error
}

var shippedFull = sync.OnceValue(func() shipped {
	m, v, err := ParseWithValues(Source)
	return shipped{m, v, err}
})

func Shipped() (*Manifest, error) {
	s := shippedFull()
	return s.manifest, s.err
}

func ShippedValues() (*Values, error) {
	s := shippedFull()
	return s.values, s.err
}

var BaselineSh = sync.OnceValue(func() string {
	m, err := Shipped()
	if err != nil {
		slog.Error("host baseline manifest is invalid; baseline reported as unknown", "error", err)
		return ""
	}
	return RenderBaselineSh(m)
})

func EvaluateShipped(out string) ([]Issue, bool) {
	m, err := Shipped()
	if err != nil {
		return nil, false
	}
	return Evaluate(out, m)
}
