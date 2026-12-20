package main

import (
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/winenv"
)

func printWinenvReport(herdrErr string) {
	winenv.RefreshPath()
	fmt.Println(winenv.Report(winenv.Check(), herdrErr))
}
