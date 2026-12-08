package core

import (
	"bytes"
	"sort"
	"unicode/utf8"
)

const MaxUpload = 25 * 1024 * 1024

const (
	ooxmlMaxEntries          = 4096
	ooxmlMaxCentralDirectory = 1024 * 1024
	ooxmlMaxUncompressed     = 512 * 1024 * 1024
	ooxmlAllowedFlags        = 1<<1 | 1<<2 | 1<<3 | 1<<11
	ooxmlDataDescriptor      = 0x08074b50
)

var (
	ooxmlEOCD    = []byte("PK\x05\x06")
	ooxmlCentral = []byte("PK\x01\x02")
	ooxmlLocal   = []byte("PK\x03\x04")
)

func ValidFor(data []byte, requiredRoot string) bool {
	entries, ok := parseDirectory(data)
	if !ok {
		return false
	}
	for _, name := range []string{"[Content_Types].xml", "_rels/.rels", requiredRoot} {
		if !entries[name] {
			return false
		}
	}
	return true
}

func parseDirectory(data []byte) (map[string]bool, bool) {
	if len(data) < 22 || len(data) > MaxUpload {
		return nil, false
	}
	eocd, ok := findEOCD(data)
	if !ok {
		return nil, false
	}
	disk, ok1 := u16At(data, eocd+4)
	centralDisk, ok2 := u16At(data, eocd+6)
	entriesOnDisk, ok3 := u16At(data, eocd+8)
	entryCount16, ok4 := u16At(data, eocd+10)
	centralSize, ok5 := u32At(data, eocd+12)
	centralOffset, ok6 := u32At(data, eocd+16)
	if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6) {
		return nil, false
	}
	entryCount := int(entryCount16)
	if disk != 0 || centralDisk != 0 || int(entriesOnDisk) != entryCount || entryCount == 0 || entryCount > ooxmlMaxEntries || entryCount16 == 0xFFFF {
		return nil, false
	}
	cOffset := int(centralOffset)
	cSize := int(centralSize)
	centralEnd := cOffset + cSize
	if cSize > ooxmlMaxCentralDirectory || centralEnd != eocd {
		return nil, false
	}

	cursor := cOffset
	entries := make(map[string]bool, entryCount)
	type span struct{ start, end int }
	ranges := make([]span, 0, entryCount)
	var uncompressedTotal uint64
	for i := 0; i < entryCount; i++ {
		if cursor+46 > len(data) || !bytes.Equal(data[cursor:cursor+4], ooxmlCentral) {
			return nil, false
		}
		madeBy, _ := u16At(data, cursor+4)
		flags, _ := u16At(data, cursor+8)
		method, _ := u16At(data, cursor+10)
		crc, _ := u32At(data, cursor+16)
		compressedSize, _ := u32At(data, cursor+20)
		uncompressedSize, _ := u32At(data, cursor+24)
		nameLen := int(mustU16(data, cursor+28))
		extraLen := int(mustU16(data, cursor+30))
		commentLen := int(mustU16(data, cursor+32))
		diskStart, _ := u16At(data, cursor+34)
		externalAttrs, _ := u32At(data, cursor+38)
		localOffset32, _ := u32At(data, cursor+42)
		if nameLen == 0 || diskStart != 0 || nameLen > 4096 || flags&^ooxmlAllowedFlags != 0 || (method == 0 && flags&0x0006 != 0) || (method != 0 && method != 8) {
			return nil, false
		}
		if compressedSize == 0xFFFFFFFF || uncompressedSize == 0xFFFFFFFF || localOffset32 == 0xFFFFFFFF || diskStart == 0xFFFF {
			return nil, false
		}
		recordEnd := cursor + 46 + nameLen + extraLen + commentLen
		if recordEnd > centralEnd {
			return nil, false
		}
		nameStart := cursor + 46
		name := data[nameStart : nameStart+nameLen]
		if !safeName(name) || (flags&(1<<11) != 0 && !utf8.Valid(name)) {
			return nil, false
		}
		extraStart := nameStart + nameLen
		extra := data[extraStart : extraStart+extraLen]
		if !validExtra(extra) {
			return nil, false
		}
		uSize := uint64(uncompressedSize)
		uncompressedTotal += uSize
		if uncompressedTotal > ooxmlMaxUncompressed || (method == 0 && compressedSize != uncompressedSize) {
			return nil, false
		}

		hostOS := madeBy >> 8
		mode := uint16(externalAttrs >> 16)
		fileType := mode & 0o170000
		if hostOS == 3 && fileType != 0 && fileType != 0o040000 && fileType != 0o100000 {
			return nil, false
		}
		isDirectory := bytes.HasSuffix(name, []byte("/")) || externalAttrs&0x10 != 0 || (hostOS == 3 && fileType == 0o040000)
		isFile := !isDirectory && uSize != 0

		localOffset := int(localOffset32)
		localEnd, ok := validateLocal(data, cOffset, localOffset, name, flags, method, crc, compressedSize, uncompressedSize)
		if !ok {
			return nil, false
		}
		ranges = append(ranges, span{localOffset, localEnd})
		key := string(name)
		if _, dup := entries[key]; dup {
			return nil, false
		}
		entries[key] = isFile
		cursor = recordEnd
	}
	if cursor != centralEnd {
		return nil, false
	}
	sort.Slice(ranges, func(i, j int) bool {
		if ranges[i].start != ranges[j].start {
			return ranges[i].start < ranges[j].start
		}
		return ranges[i].end < ranges[j].end
	})
	for i := 1; i < len(ranges); i++ {
		if ranges[i-1].end > ranges[i].start {
			return nil, false
		}
	}
	return entries, true
}

func findEOCD(data []byte) (int, bool) {
	last := len(data) - 22
	if last < 0 {
		return 0, false
	}
	first := last - 0xFFFF
	if first < 0 {
		first = 0
	}
	for at := last; at >= first; at-- {
		if !bytes.Equal(data[at:at+4], ooxmlEOCD) {
			continue
		}
		commentLen, ok := u16At(data, at+20)
		if ok && at+22+int(commentLen) == len(data) {
			return at, true
		}
	}
	return 0, false
}

func validateLocal(data []byte, centralOffset, localOffset int, name []byte, flags, method uint16, crc, compressedSize, uncompressedSize uint32) (int, bool) {
	if localOffset+30 > centralOffset || !bytes.Equal(data[localOffset:localOffset+4], ooxmlLocal) {
		return 0, false
	}
	localFlags := mustU16(data, localOffset+6)
	localMethod := mustU16(data, localOffset+8)
	localCRC := mustU32(data, localOffset+14)
	localCompressed := mustU32(data, localOffset+18)
	localUncompressed := mustU32(data, localOffset+22)
	nameLen := int(mustU16(data, localOffset+26))
	extraLen := int(mustU16(data, localOffset+28))
	nameStart := localOffset + 30
	if nameStart+nameLen > len(data) {
		return 0, false
	}
	localName := data[nameStart : nameStart+nameLen]
	extraStart := nameStart + nameLen
	if extraStart+extraLen > len(data) {
		return 0, false
	}
	extra := data[extraStart : extraStart+extraLen]
	if localFlags != flags || localMethod != method || !bytes.Equal(localName, name) || !validExtra(extra) {
		return 0, false
	}
	if flags&(1<<3) == 0 {
		if localCRC != crc || localCompressed != compressedSize || localUncompressed != uncompressedSize {
			return 0, false
		}
	} else if (localCRC != 0 && localCRC != crc) || (localCompressed != 0 && localCompressed != compressedSize) || (localUncompressed != 0 && localUncompressed != uncompressedSize) {
		return 0, false
	}
	payloadEnd := extraStart + extraLen + int(compressedSize)
	if payloadEnd > centralOffset {
		return 0, false
	}
	if flags&(1<<3) == 0 {
		return payloadEnd, true
	}
	sig, ok := u32At(data, payloadEnd)
	if !ok {
		return 0, false
	}
	descriptor := payloadEnd
	if sig == ooxmlDataDescriptor {
		descriptor += 4
	}
	dCRC, ok1 := u32At(data, descriptor)
	dCompressed, ok2 := u32At(data, descriptor+4)
	dUncompressed, ok3 := u32At(data, descriptor+8)
	if !(ok1 && ok2 && ok3) || dCRC != crc || dCompressed != compressedSize || dUncompressed != uncompressedSize {
		return 0, false
	}
	end := descriptor + 12
	if end > centralOffset {
		return 0, false
	}
	return end, true
}

func validExtra(b []byte) bool {
	for len(b) != 0 {
		if len(b) < 4 {
			return false
		}
		tag := mustU16(b, 0)
		n := int(mustU16(b, 2))
		if tag == 0x0001 || len(b) < 4+n {
			return false
		}
		b = b[4+n:]
	}
	return true
}

func safeName(name []byte) bool {
	if len(name) == 0 || name[0] == '/' || bytes.IndexByte(name, '\\') >= 0 || bytes.IndexByte(name, ':') >= 0 {
		return false
	}
	for _, c := range name {
		if c == 0 || c < 0x20 {
			return false
		}
	}
	for _, part := range bytes.Split(name, []byte("/")) {
		if string(part) == ".." || string(part) == "." {
			return false
		}
	}
	return true
}

func u16At(data []byte, at int) (uint16, bool) {
	if at < 0 || at+2 > len(data) {
		return 0, false
	}
	return uint16(data[at]) | uint16(data[at+1])<<8, true
}

func u32At(data []byte, at int) (uint32, bool) {
	if at < 0 || at+4 > len(data) {
		return 0, false
	}
	return uint32(data[at]) | uint32(data[at+1])<<8 | uint32(data[at+2])<<16 | uint32(data[at+3])<<24, true
}

func mustU16(data []byte, at int) uint16 {
	v, _ := u16At(data, at)
	return v
}

func mustU32(data []byte, at int) uint32 {
	v, _ := u32At(data, at)
	return v
}
