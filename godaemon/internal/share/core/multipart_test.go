package core

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
)

type formPart struct {
	name     string
	filename *string
	data     []byte
}

func fileName(s string) *string { return &s }

func buildForm(boundary string, parts []formPart) []byte {
	var out bytes.Buffer
	for _, p := range parts {
		out.WriteString(fmt.Sprintf("--%s\r\n", boundary))
		if p.filename != nil {
			out.WriteString(fmt.Sprintf("Content-Disposition: form-data; name=\"%s\"; filename=\"%s\"\r\nContent-Type: application/octet-stream\r\n\r\n", p.name, *p.filename))
		} else {
			out.WriteString(fmt.Sprintf("Content-Disposition: form-data; name=\"%s\"\r\n\r\n", p.name))
		}
		out.Write(p.data)
		out.WriteString("\r\n")
	}
	out.WriteString(fmt.Sprintf("--%s--\r\n", boundary))
	return out.Bytes()
}

func TestFilePartTheFileFieldComesOutByteForByte(t *testing.T) {
	data := []byte("line1\r\n--not-the-boundary\r\nline3\x00\xff")
	body := buildForm("----WebKitFormBoundaryX1", []formPart{
		{name: "note", data: []byte("hi")},
		{name: "file", filename: fileName("報表.csv"), data: data},
	})
	name, got, err := FilePart("multipart/form-data; boundary=----WebKitFormBoundaryX1", body)
	if err != nil {
		t.Fatal(err)
	}
	if name != "報表.csv" || !bytes.Equal(got, data) {
		t.Fatalf("got %q %q", name, got)
	}
	_, quoted, err := FilePart(`multipart/form-data; boundary="----WebKitFormBoundaryX1"`, body)
	if err != nil || !bytes.Equal(quoted, data) {
		t.Fatalf("quoted boundary: %v %q", err, quoted)
	}
}

func TestFilePartAnythingOffShapeIsRefused(t *testing.T) {
	body := buildForm("B", []formPart{{name: "file", filename: fileName("a.txt"), data: []byte("x")}})
	expect := func(ct string, b []byte, want error, why string) {
		t.Helper()
		_, _, err := FilePart(ct, b)
		if !errors.Is(err, want) {
			t.Fatalf("%s: got %v want %v", why, err, want)
		}
	}
	expect("application/octet-stream", body, ErrBadMultipart, "not multipart")
	expect("multipart/form-data", body, ErrBadMultipart, "no boundary")
	expect("multipart/form-data; boundary=C", body, ErrBadMultipart, "wrong boundary")
	expect("multipart/form-data; boundary=B", body[:len(body)-12], ErrBadMultipart, "truncated")
	expect("multipart/form-data; boundary=B", buildForm("B", []formPart{{name: "other", filename: fileName("a.txt"), data: []byte("x")}}), ErrNoFile, "no file field")
	expect("multipart/form-data; boundary=B", buildForm("B", []formPart{
		{name: "file", filename: fileName("a.txt"), data: []byte("x")},
		{name: "file", filename: fileName("b.txt"), data: []byte("y")},
	}), ErrBadMultipart, "one file at a time")
	expect("multipart/form-data; boundary=B", buildForm("B", []formPart{{name: "file", data: []byte("x")}}), ErrBadMultipart, "file without filename")
}

func TestFilePartABoundaryPrefixInsideTheContentIsNotADelimiter(t *testing.T) {
	data := []byte("x\r\n--Bzz\r\nmore")
	body := buildForm("B", []formPart{{name: "file", filename: fileName("a.txt"), data: data}})
	name, got, err := FilePart("multipart/form-data; boundary=B", body)
	if err != nil || name != "a.txt" || !bytes.Equal(got, data) {
		t.Fatalf("%v %q %q", err, name, got)
	}
}

func TestFilePartAFilenameWithASemicolonOrAnEqualsSignSurvives(t *testing.T) {
	body := buildForm("B", []formPart{{name: "file", filename: fileName("報價;v2=final.pdf"), data: []byte("%PDF-1.7")}})
	name, got, err := FilePart("multipart/form-data; boundary=B", body)
	if err != nil || name != "報價;v2=final.pdf" || string(got) != "%PDF-1.7" {
		t.Fatalf("%v %q %q", err, name, got)
	}
	body = buildForm("B", []formPart{
		{name: "note", data: []byte("hi")},
		{name: "file", filename: fileName("a;b.png"), data: []byte("png")},
	})
	name, _, err = FilePart("multipart/form-data; boundary=B", body)
	if err != nil || name != "a;b.png" {
		t.Fatalf("%v %q", err, name)
	}
}
