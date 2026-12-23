package config_test

import (
	"strings"
	"testing"
)

func TestARetiredBuildRemoteSectionStillLoadsAndSurvivesAWrite(t *testing.T) {
	const retired = "[build.remote]\nenabled = true\nhost = \"builder\"\nssh_port = 0\ncargo_jobs = \"many\" # wrong type\nmax_load = 1.5\n\n" +
		"[[build.remote.hosts]]\nenabled = \"yes\"\n\n[[build.remote.hosts]]\nhost = \"second\"\nmax_concurrent = -1\n"
	path := scratch(t, "[server]\nherdr_session = 'mine'\n\n[build]\nmax_concurrent = 3\n\n"+retired)
	s := openStore(t, path)
	cfg, err := s.Get()
	if err != nil || cfg.Build.MaxConcurrent != 3 {
		t.Fatalf("a file that still carries [build.remote] must load: %+v %v", cfg.Build, err)
	}
	if err := s.Update(t.Context(), setHerdr("edited")); err != nil {
		t.Fatal(err)
	}
	got := string(mustRead(t, path))
	if !strings.Contains(got, retired) || !strings.Contains(got, "edited") {
		t.Fatalf("the write must keep the retired section byte for byte:\n%s", got)
	}
}
