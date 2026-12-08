//go:build !unix

package core

import "errors"

var errBudgetUnsupported = errors.New("unsupported_on_windows: fd-anchored sandbox measurement")

func MeasureLocal(dataDir, workspace, botID string) (Measured, error) {
	return Measured{}, errBudgetUnsupported
}
