package main

import "testing"

func TestNoArgumentsCountsOnlyBareProgramNameAsDoubleClick(t *testing.T) {
	if !noArguments([]string{`C:\am\agents-managerd.exe`}) {
		t.Fatal("program name only must count as a double click")
	}
	if !noArguments([]string{}) {
		t.Fatal("empty argv must count as no arguments")
	}
	for _, args := range [][]string{
		{"agents-managerd.exe", "serve"},
		{"agents-managerd.exe", "hook", "claude"},
		{"agents-managerd.exe", ""},
	} {
		if noArguments(args) {
			t.Fatalf("%q must not count as no arguments", args)
		}
	}
}

func TestOccupantOnlyOurHealthzAnswersCountAsRunningDaemon(t *testing.T) {
	if got := occupant(200, `{"ok":true,"db_ms":0}`); got != occupantReady {
		t.Fatalf("ready answer classified %v", got)
	}
	for _, body := range []string{
		`{"error":"starting","message":"x"}`,
		`{"ok":false,"error":"db_unavailable","detail":"x"}`,
	} {
		if got := occupant(503, body); got != occupantStarting {
			t.Fatalf("starting answer %q classified %v", body, got)
		}
	}
	for _, tc := range []struct {
		status int
		body   string
	}{
		{200, "<html></html>"},
		{200, `{"ok":true}`},
		{200, "true"},
		{404, `{"error":"starting"}`},
		{503, ""},
	} {
		if got := occupant(tc.status, tc.body); got != occupantOther {
			t.Fatalf("(%d, %q) classified %v, want other program", tc.status, tc.body, got)
		}
	}
}
