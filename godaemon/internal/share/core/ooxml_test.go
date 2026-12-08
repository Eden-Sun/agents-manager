package core

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"testing"
)

type zipEntry struct {
	name string
	data []byte
}

func zipStored(entries []zipEntry) []byte {
	var out bytes.Buffer
	var central bytes.Buffer
	u16 := func(b *bytes.Buffer, v uint16) { binary.Write(b, binary.LittleEndian, v) }
	u32 := func(b *bytes.Buffer, v uint32) { binary.Write(b, binary.LittleEndian, v) }
	for _, e := range entries {
		offset := uint32(out.Len())
		crc := crc32.ChecksumIEEE(e.data)
		u32(&out, 0x04034b50)
		u16(&out, 20)
		u16(&out, 0)
		u16(&out, 0)
		u16(&out, 0)
		u16(&out, 0)
		u32(&out, crc)
		u32(&out, uint32(len(e.data)))
		u32(&out, uint32(len(e.data)))
		u16(&out, uint16(len(e.name)))
		u16(&out, 0)
		out.WriteString(e.name)
		out.Write(e.data)
		u32(&central, 0x02014b50)
		u16(&central, 20)
		u16(&central, 20)
		u16(&central, 0)
		u16(&central, 0)
		u16(&central, 0)
		u16(&central, 0)
		u32(&central, crc)
		u32(&central, uint32(len(e.data)))
		u32(&central, uint32(len(e.data)))
		u16(&central, uint16(len(e.name)))
		u16(&central, 0)
		u16(&central, 0)
		u16(&central, 0)
		u16(&central, 0)
		u32(&central, 0)
		u32(&central, offset)
		central.WriteString(e.name)
	}
	centralOffset := uint32(out.Len())
	centralSize := uint32(central.Len())
	out.Write(central.Bytes())
	u32(&out, 0x06054b50)
	u16(&out, 0)
	u16(&out, 0)
	u16(&out, uint16(len(entries)))
	u16(&out, uint16(len(entries)))
	u32(&out, centralSize)
	u32(&out, centralOffset)
	u16(&out, 0)
	return out.Bytes()
}

func officePackage(root string) []zipEntry {
	return []zipEntry{
		{"[Content_Types].xml", []byte("<Types/>")},
		{"_rels/.rels", []byte("<Relationships/>")},
		{root, []byte("<root/>")},
	}
}

func TestOOXMLValidForRequiresTheThreePartsAndTheRootIsPerFormat(t *testing.T) {
	for _, c := range []struct{ name, root string }{
		{"report.docx", "word/document.xml"},
		{"sheet.xlsx", "xl/workbook.xml"},
		{"slides.pptx", "ppt/presentation.xml"},
	} {
		if !ValidFor(zipStored(officePackage(c.root)), c.root) {
			t.Fatalf("%s: a well-formed package must pass", c.name)
		}
		if ValidFor(zipStored([]zipEntry{{"arbitrary.bin", []byte("payload")}}), c.root) {
			t.Fatalf("%s: a generic archive must be refused", c.name)
		}
		if ValidFor(zipStored(officePackage("other/root.xml")[:2]), c.root) {
			t.Fatalf("%s: a missing document root must be refused", c.name)
		}
		if ValidFor(zipStored([]zipEntry{{"[Content_Types].xml", []byte("<Types/>")}}), c.root) {
			t.Fatalf("%s: content types alone is not an Office package", c.name)
		}
		if ValidFor([]byte("PK\x03\x04"), c.root) {
			t.Fatalf("%s: a truncated archive must be refused", c.name)
		}
	}
}

func TestOOXMLOverlappingLocalEntriesAreRefused(t *testing.T) {
	data := zipStored(officePackage("word/document.xml"))
	eocd := len(data) - 22
	centralOffset := int(binary.LittleEndian.Uint32(data[eocd+16 : eocd+20]))
	payloadOffset := 30 + len("[Content_Types].xml")
	extended := uint32(centralOffset - payloadOffset)
	binary.LittleEndian.PutUint32(data[18:22], extended)
	binary.LittleEndian.PutUint32(data[22:26], extended)
	binary.LittleEndian.PutUint32(data[centralOffset+20:centralOffset+24], extended)
	binary.LittleEndian.PutUint32(data[centralOffset+24:centralOffset+28], extended)
	if ValidFor(data, "word/document.xml") {
		t.Fatal("overlapping local entries must be refused")
	}
}

func TestOOXMLEntryCountLimitIsEnforced(t *testing.T) {
	entries := officePackage("word/document.xml")
	for i := 0; i < 4094; i++ {
		entries = append(entries, zipEntry{fmt.Sprintf("filler/%d.bin", i), nil})
	}
	if ValidFor(zipStored(entries), "word/document.xml") {
		t.Fatal("entry-count limit must be enforced")
	}
}

func TestOOXMLCentralDirectorySizeLimitIsEnforced(t *testing.T) {
	entries := officePackage("word/document.xml")
	for i := 0; i < 1024; i++ {
		name := fmt.Sprintf("%s-%d", string(bytes.Repeat([]byte("x"), 1020)), i)
		entries = append(entries, zipEntry{name, nil})
	}
	if ValidFor(zipStored(entries), "word/document.xml") {
		t.Fatal("central-directory size limit must be enforced")
	}
}
