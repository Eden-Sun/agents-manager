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
	names := map[string]bool{"cue-old.pcm": false, "line-a.pcm": true, "again-a.pcm": true, "name-a.pcm": true}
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
