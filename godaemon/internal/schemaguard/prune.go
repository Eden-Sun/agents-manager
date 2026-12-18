package schemaguard

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const KeepMigrationBackups = 2

func isMigrationBackupName(dbBase, name string) bool {
	mid, ok := strings.CutPrefix(name, dbBase+".v")
	if !ok {
		return false
	}
	mid, ok = strings.CutSuffix(mid, ".bak")
	if !ok {
		return false
	}
	version, stamp, stamped := strings.Cut(mid, ".")
	if !allDigits(version) {
		return false
	}
	if !stamped {
		return true
	}
	_, err := time.Parse("20060102T150405Z", stamp)
	return err == nil
}

func allDigits(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

func PruneMigrationBackups(dbPath string, keep int) ([]string, error) {
	dir, base := filepath.Dir(dbPath), filepath.Base(dbPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type backup struct {
		path string
		mod  time.Time
	}
	var found []backup
	for _, e := range entries {
		if !e.Type().IsRegular() || !isMigrationBackupName(base, e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		found = append(found, backup{path: filepath.Join(dir, e.Name()), mod: info.ModTime()})
	}
	slices.SortFunc(found, func(a, b backup) int {
		if c := b.mod.Compare(a.mod); c != 0 {
			return c
		}
		return strings.Compare(b.path, a.path)
	})
	var removed []string
	var errs []error
	for _, b := range found[min(max(keep, 1), len(found)):] {
		if err := os.Remove(b.path); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, b.path)
	}
	return removed, errors.Join(errs...)
}
