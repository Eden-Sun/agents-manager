//go:build !windows

package runwire

const shimPathScrub = ` export PATH="$(printf %s "$PATH" | tr ':' '\n' | grep -v '/bots/[^/]*/bin$' | tr '\n' ':' | sed 's/:$//')"; export PATH=`

func shimExportLine(quotedDir string) string {
	return shimPathScrub + quotedDir + ":\"$PATH\"\n"
}
