package config

import "testing"

func TestMuseAPIDefaultIsDisabled(t *testing.T) {
	c := DefaultConfig()
	if c.MuseAPI.Enabled || c.MuseAPI.KeyFile != "" {
		t.Fatalf("default muse_api = %+v", c.MuseAPI)
	}
	parsed, err := Parse([]byte("[server]\nlisten = \"127.0.0.1:7788\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.MuseAPI.Enabled || parsed.MuseAPI.KeyFile != "" {
		t.Fatalf("absent muse_api must stay disabled, got %+v", parsed.MuseAPI)
	}
}

func TestMuseAPISectionParses(t *testing.T) {
	parsed, err := Parse([]byte("[muse_api]\nenabled = true\nkey_file = \"~/keys/muse-api-key\"\nsmall_model = \"muse-wonder-1.0\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.MuseAPI.Enabled || parsed.MuseAPI.KeyFile != "~/keys/muse-api-key" || parsed.MuseAPI.SmallModel != "muse-wonder-1.0" {
		t.Fatalf("muse_api = %+v", parsed.MuseAPI)
	}
	port := parsed.MuseAPI.ToPort()
	if !port.Enabled || port.KeyFile != "~/keys/muse-api-key" || port.SmallModel != "muse-wonder-1.0" {
		t.Fatalf("port muse_api = %+v", port)
	}
}
