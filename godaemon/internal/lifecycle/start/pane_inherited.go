package start

const maxPaneSwaps = 2

var paneShellInherited = inheritedPaneShell

func onlyOlderChildren(shellBorn int64, childBorn []int64) bool {
	if shellBorn <= 0 || len(childBorn) == 0 {
		return false
	}
	for _, born := range childBorn {
		if born <= 0 || born >= shellBorn {
			return false
		}
	}
	return true
}
