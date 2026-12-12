package main

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestTestsAssembleThroughTheHelperThatCleansRoutesUp(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test files: %v", err)
	}
	direct := regexp.MustCompile(`(^|[^.\w])buildCore\(`)
	for _, name := range files {
		if name == "route_runtime_test.go" || name == "shadow_guard_test.go" {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if at := direct.FindIndex(src); at != nil {
			t.Errorf("%s assembles a core without buildCoreForTest: its routes leak into later tests", name)
		}
	}
}
