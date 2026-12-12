package db

import (
	"fmt"
	"os"
)

func prepareLiveDB(dataDir string) error {
	info, err := os.Lstat(Path(dataDir))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("expected existing regular database in %s", dataDir)
	}
	return nil
}
