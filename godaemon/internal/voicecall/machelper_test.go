package voicecall

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTheCommittedMacHelperIsBuiltFromTheSourceBesideIt(t *testing.T) {
	const dir = "machelper"
	read := func(name string) []byte {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var sources, lines, listed []string
	for _, line := range strings.Split(strings.TrimSpace(string(read("SHA256SUMS"))), "\n") {
		want, name, _ := strings.Cut(line, "  ")
		sum := sha256.Sum256(read(name))
		if hex.EncodeToString(sum[:]) != want {
			t.Errorf("%s is not the file the helper was built from; run machelper/build.sh on a Mac", name)
		}
		listed = append(listed, name)
		if name != "agm-call" {
			lines = append(lines, line+"\n")
		}
	}
	swift, err := filepath.Glob(filepath.Join(dir, "*.swift"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range swift {
		sources = append(sources, filepath.Base(f))
	}
	if want := append(sources, "build.sh", "agm-call"); len(sources) == 0 || !slices.Equal(listed, want) {
		t.Errorf("SHA256SUMS lists %v, want %v", listed, want)
	}
	id := sha256.Sum256([]byte(strings.Join(lines, "")))
	if !bytes.Contains(MacHelper(), []byte(hex.EncodeToString(id[:])[:16])) {
		t.Error("the embedded helper carries another build id than its source")
	}
	if !bytes.HasPrefix(MacHelper(), []byte{0xcf, 0xfa, 0xed, 0xfe, 0x0c, 0, 0, 1}) || !bytes.Contains(MacHelper(), []byte("dev.agman.agm-call")) {
		t.Error("the embedded helper is not the signed Apple silicon program")
	}
	if !bytes.Contains(read("common.swift"), fmt.Appendf(nil, "let protocolVersion = %d\n", macProtocol)) {
		t.Error("the helper speaks another protocol version")
	}
}
