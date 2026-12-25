package voicecall

import (
	"bytes"
	"io"
	"os"
	"runtime"
	"testing"
)

func TestPreparedFilesArePrivate(t *testing.T) {
	a := NewALSA(t.TempDir())
	if err := a.Prepare(); err != nil {
		t.Fatal(err)
	}
	conf := a.path(confFile)
	if !UsesCallAudio(map[string]string{"ALSA_CONFIG_PATH": conf}) && runtime.GOOS != "windows" {
		t.Fatal("the voice identity is recognised by its ALSA file")
	}
	if UsesCallAudio(map[string]string{"ALSA_CONFIG_PATH": "/etc/asound.conf"}) || UsesCallAudio(nil) {
		t.Fatal("an ordinary identity was taken for the voice identity")
	}
	if len(alsaPlugin) == 0 {
		return
	}
	for path, want := range map[string]os.FileMode{a.Dir: 0o700, conf: 0o600, a.path(pluginFile()): 0o600} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v %v", path, st, err)
		}
	}
	if files, _ := os.ReadDir(a.Dir); len(files) != 2 {
		t.Errorf("unexpected files: %v", files)
	}
	inUse, err := os.Open(a.path(pluginFile()))
	if err != nil {
		t.Fatal(err)
	}
	defer inUse.Close()
	older := a.path("agm-0123456789abcdef.so")
	for path, data := range map[string]string{a.path(pluginFile()): "damaged", older: "old"} {
		if err := os.Remove(path); err != nil && path != older {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Prepare(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(a.path(pluginFile())); !bytes.Equal(got, alsaPlugin) {
		t.Error("a damaged plugin was not replaced")
	}
	if got, _ := io.ReadAll(inUse); !bytes.Equal(got, alsaPlugin) {
		t.Error("the file a running Claude has open was changed")
	}
	if _, err := os.Stat(older); !os.IsNotExist(err) {
		t.Errorf("an older plugin is left: %v", err)
	}
}
