package baseline

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const opsHostBaseline = "../../../../ops/host-baseline"

func embeddedAssetFiles() map[string]string {
	return map[string]string{
		"baseline.toml":                   Source,
		"templates/CLAUDE.md":             templateClaudeMD,
		"templates/RTK.md":                templateRTKMD,
		"templates/statusline-command.sh": templateStatusline,
	}
}

func treeFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func TestEmbeddedAssetsAreByteIdenticalToOpsHostBaseline(t *testing.T) {
	t.Parallel()
	for rel, got := range embeddedAssetFiles() {
		want, err := os.ReadFile(filepath.Join(opsHostBaseline, rel))
		if err != nil {
			t.Fatal(err)
		}
		if string(want) != got {
			t.Fatalf("%s differs from ops/host-baseline (embedded %d bytes, ops %d bytes)", rel, len(got), len(want))
		}
	}
}

func TestEmbeddedAssetsAndOpsTreeHoldTheSameFiles(t *testing.T) {
	t.Parallel()
	var embedded []string
	for rel := range embeddedAssetFiles() {
		embedded = append(embedded, rel)
	}
	slices.Sort(embedded)
	if ops := treeFiles(t, opsHostBaseline); !slices.Equal(ops, embedded) {
		t.Fatalf("ops/host-baseline holds %v, embedded %v", ops, embedded)
	}
	if assets := treeFiles(t, "assets"); !slices.Equal(assets, embedded) {
		t.Fatalf("assets/ holds %v, embedded %v", assets, embedded)
	}
}

func TestShippedTemplatesKeepTheirRustNamesAndModes(t *testing.T) {
	t.Parallel()
	want := []struct{ name, mode string }{
		{"CLAUDE.md", "600"},
		{"RTK.md", "600"},
		{"statusline-command.sh", "700"},
	}
	if len(Templates) != len(want) {
		t.Fatalf("got %d templates, want %d", len(Templates), len(want))
	}
	for i, w := range want {
		got := Templates[i]
		if got.Name != w.name || got.Mode != w.mode {
			t.Fatalf("template %d is %s %s, want %s %s", i, got.Name, got.Mode, w.name, w.mode)
		}
		ops, err := os.ReadFile(filepath.Join(opsHostBaseline, "templates", w.name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSuffix(got.Content, "\n") != strings.TrimSuffix(string(ops), "\n") {
			t.Fatalf("template %s content differs from ops", w.name)
		}
	}
}
