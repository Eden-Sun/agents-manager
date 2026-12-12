package core

import "strings"

func intentRequester(caller string) string {
	return strings.Replace(caller, " /api/", " /", 1)
}
