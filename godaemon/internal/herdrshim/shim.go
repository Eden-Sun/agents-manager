package herdrshim

import (
	_ "embed"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
)

//go:embed assets/herdr.sh
var herdrSH string

//go:embed assets/cargo.sh
var cargoSH string

//go:embed assets/kill.sh.tmpl
var killShimTemplate string

//go:embed assets/agm.py
var agmPy string

//go:embed assets/muse.sh
var museSH string

//go:embed assets/bun.sh
var bunSH string

const (
	NameHerdr   = "herdr"
	NameCargo   = "cargo"
	NamePkill   = "pkill"
	NameKillall = "killall"
	NameAgm     = "agm"
	NameMuse    = "muse"
	NameBun     = "bun"
	NameBunx    = "bunx"
)

const killDeniedExit = 2

type Shim struct {
	Name    string
	Content string
}

func HerdrShim() string { return herdrSH }

func CargoShim() string { return cargoSH }

func AgmShim() string { return agmPy }

func MuseShim() string { return museSH }

func BunShim() string { return bunSH }

func KillShim() string {
	return strings.NewReplacer(
		"@AM_HOW_TO@", killguard.HowTo,
		"@AM_DENIED_EXIT@", strconv.Itoa(killDeniedExit),
	).Replace(killShimTemplate)
}

func Shims() []Shim {
	kill := KillShim()
	return []Shim{
		{Name: NameHerdr, Content: herdrSH},
		{Name: NameCargo, Content: cargoSH},
		{Name: NamePkill, Content: kill},
		{Name: NameKillall, Content: kill},
		{Name: NameAgm, Content: agmPy},
		{Name: NameMuse, Content: museSH},
		{Name: NameBun, Content: bunSH},
		{Name: NameBunx, Content: bunSH},
	}
}
