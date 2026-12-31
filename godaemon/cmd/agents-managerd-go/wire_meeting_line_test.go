package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheUnusedCueSoundIsRemovedAndTheOtherSoundsStay(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, meetingFolder)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{
		"cue-568e3dc47c892bff.pcm": false, "line-a.pcm": true, "again-a.pcm": true, "name-a.pcm": true,
		"cue-notes.txt": true, "cue-568e3dc47c892bff.pcm.bak": true, "cue-568E3DC47C892BFF.pcm": true, "cue-568e3dc47c892bf.pcm": true,
	}
	for _, name := range []string{"cue-x", "cue-0123456789abcdef.pcm"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Error("a directory was removed", name, err)
			}
		}()
	}
	for name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	(&core{}).newMeetings(data, nil, nil)
	for name, kept := range names {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != kept {
			t.Error(name, err)
		}
	}
}
