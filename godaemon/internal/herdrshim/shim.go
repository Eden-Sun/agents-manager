package herdrshim

import (
	_ "embed"
)

//go:embed assets/herdr.sh
var herdrSH string

//go:embed assets/agm.py
var agmPy string

const (
	NameHerdr = "herdr"
	NameAgm   = "agm"
)

type Shim struct {
	Name    string
	Content string
}

func HerdrShim() string { return herdrSH }

func AgmShim() string { return agmPy }

func Shims() []Shim {
	return []Shim{
		{Name: NameHerdr, Content: herdrSH},
		{Name: NameAgm, Content: agmPy},
	}
}
