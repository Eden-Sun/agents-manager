//go:build windows

package runwire

import "strings"

const shimPathScrubPS = ` $env:Path = ($env:Path -split ';' | Where-Object { $_ -and $_ -notmatch '\\bots\\[^\\]+\\bin$' }) -join ';'; `

var psQuoteMarks = strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019", "\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")

func shimExportLine(quotedDir string) string {
	dir := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(quotedDir, "'"), "'"), `'\''`, "'")
	return shimPathScrubPS + `$env:Path = '` + psQuoteMarks.Replace(dir) + `;' + $env:Path` + "\n"
}
