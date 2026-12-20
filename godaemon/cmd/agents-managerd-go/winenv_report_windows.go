package main

import (
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/winenv"
)

func printWinenvReport() {
	winenv.RefreshPath()
	fmt.Println(winenv.Report(winenv.Check(), ""))
}
