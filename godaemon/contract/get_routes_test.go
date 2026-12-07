package contract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type getRouteEntry struct {
	Path        string `json:"path"`
	Source      string `json:"source"`
	RustHandler string `json:"rust_handler"`
	Group       string `json:"group"`
	Notes       string `json:"notes"`
}

func TestGetRoutesFixtureMatchesScopeMatrix(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("fixtures", "get_routes.json"))
	if err != nil {
		t.Fatalf("read get_routes.json: %v", err)
	}
	var routes []getRouteEntry
	if err := json.Unmarshal(raw, &routes); err != nil {
		t.Fatalf("unmarshal get_routes.json: %v", err)
	}
	cases, err := LoadCases(filepath.Join("fixtures", "scope_matrix.json"))
	if err != nil {
		t.Fatalf("load scope_matrix.json: %v", err)
	}

	wantPaths := make(map[string]bool)
	for _, c := range cases {
		if c.Method == "GET" {
			wantPaths[c.Path] = true
		}
	}

	validSources := map[string]bool{
		"db":       true,
		"memory":   true,
		"mixed":    true,
		"external": true,
	}
	validGroups := map[string]bool{
		"C1":    true,
		"C2":    true,
		"C3":    true,
		"C4":    true,
		"C5":    true,
		"C6":    true,
		"C7":    true,
		"proxy": true,
	}

	seen := make(map[string]bool, len(routes))
	for i, r := range routes {
		if r.Path == "" {
			t.Fatalf("entry %d has empty path", i)
		}
		if seen[r.Path] {
			t.Fatalf("duplicate path %q", r.Path)
		}
		seen[r.Path] = true
		if !wantPaths[r.Path] {
			t.Errorf("path %q is not a GET path in scope_matrix.json", r.Path)
		}
		if !validSources[r.Source] {
			t.Errorf("path %q has invalid source %q", r.Path, r.Source)
		}
		if !validGroups[r.Group] {
			t.Errorf("path %q has invalid group %q", r.Path, r.Group)
		}
		if r.Group != "proxy" {
			if r.Source != "db" {
				t.Errorf("path %q in group %q must have source=db, got %q", r.Path, r.Group, r.Source)
			}
			if r.RustHandler == "" {
				t.Errorf("path %q in group %q has empty rust_handler", r.Path, r.Group)
			}
		}
		if r.Notes == "" {
			t.Errorf("path %q has empty notes", r.Path)
		}
	}

	for p := range wantPaths {
		if !seen[p] {
			t.Errorf("GET path %q from scope_matrix.json missing from get_routes.json", p)
		}
	}
	if len(routes) != len(wantPaths) {
		t.Errorf("route count = %d, want %d", len(routes), len(wantPaths))
	}
}
