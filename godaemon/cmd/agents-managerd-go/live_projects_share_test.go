//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLiveShareRemoveAllEnforcesMadeOwnershipUnderDataDirAndWithoutShadowDir(t *testing.T) {
	c := liveProjectsCore(t, "[server]\nlisten = '127.0.0.1:9'\n")
	root := filepath.Join(c.shadowRoot, "folders")
	c.share.sources.settings = func() (shareSettings, bool) { return shareSettings{foldersRoot: &root}, true }

	unowned := filepath.Join(root, "unowned")
	keep := shareFolderWithFile(t, unowned)
	err := c.share.admin.RemoveAll(unowned)
	if !errors.Is(err, errShareFolderNotOurs) {
		t.Fatalf("RemoveAll(unowned under data dir) err = %v, want %v", err, errShareFolderNotOurs)
	}
	if _, statErr := os.Stat(keep); statErr != nil {
		t.Fatalf("unowned file was deleted: %v", statErr)
	}

	made := filepath.Join(root, "made")
	shareFolderWithFile(t, made)
	if err := c.share.made.add(made); err != nil {
		t.Fatal(err)
	}
	savedDir := c.shadowDir
	c.shadowDir = nil
	defer func() { c.shadowDir = savedDir }()
	if err := c.share.admin.RemoveAll(made); err != nil {
		t.Fatalf("RemoveAll(made without shadowDir) err = %v", err)
	}
	if _, statErr := os.Stat(made); !os.IsNotExist(statErr) {
		t.Fatalf("made dir still exists: %v", statErr)
	}
}
