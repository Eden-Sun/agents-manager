package baseline

const (
	Critical = "critical"
	Warn     = "warn"
)

type Item struct {
	Name       string
	Severity   string
	Note       *string
	OnlyIfTool *string
}

type ClaudeKey struct {
	Name     string
	Key      string
	Severity string
	Note     *string
}

type CodexCheck int

const (
	CodexPresent CodexCheck = iota
	CodexTrue
)

type CodexKey struct {
	Key      string
	Check    CodexCheck
	Severity string
}

type Manifest struct {
	Tools          []Item
	ClaudeFiles    []Item
	ClaudeKeys     []ClaudeKey
	MacOnlyPlugins []string
	CodexFiles     []Item
	CodexKeys      []CodexKey
	HerdrFiles     []Item
	AgyRTK         string
}

func severityOf(table []Item, name string) (string, bool) {
	for _, i := range table {
		if i.Name == name {
			return i.Severity, true
		}
	}
	return "", false
}
