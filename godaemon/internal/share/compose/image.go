package compose

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

type format int

var errUnknownFormat = errors.New("unknown image format")

const (
	formatJPEG format = iota + 1
	formatPNG
	formatWebP
	formatGIF
)

func sniff(b []byte) (format, string) {
	if len(b) >= 12 && string(b[4:8]) == "ftyp" {
		switch string(b[8:12]) {
		case "heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1", "avif":
			return 0, "heic_unsupported"
		}
	}
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return formatPNG, ""
	case bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}):
		return formatJPEG, ""
	case bytes.HasPrefix(b, []byte("GIF87a")) || bytes.HasPrefix(b, []byte("GIF89a")):
		return formatGIF, ""
	case len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return formatWebP, ""
	}
	return 0, "not_an_image"
}

func decodeConfig(f format, b []byte) (image.Config, error) {
	r := bytes.NewReader(b)
	switch f {
	case formatJPEG:
		return jpeg.DecodeConfig(r)
	case formatPNG:
		return png.DecodeConfig(r)
	case formatGIF:
		return gif.DecodeConfig(r)
	case formatWebP:
		return webp.DecodeConfig(r)
	}
	return image.Config{}, errUnknownFormat
}

func decodeImage(f format, b []byte) (image.Image, error) {
	r := bytes.NewReader(b)
	switch f {
	case formatJPEG:
		return jpeg.Decode(r)
	case formatPNG:
		return png.Decode(r)
	case formatGIF:
		return gif.Decode(r)
	case formatWebP:
		return webp.Decode(r)
	}
	return nil, errUnknownFormat
}

func bytesPerPixel(m color.Model) uint64 {
	switch m {
	case color.GrayModel:
		return 1
	case color.Gray16Model:
		return 2
	case color.YCbCrModel, color.CMYKModel:
		return 3
	case color.RGBA64Model:
		return 6
	case color.NRGBA64Model:
		return 8
	}
	if p, ok := m.(color.Palette); ok {
		for _, c := range p {
			if _, _, _, a := c.RGBA(); a != 0xffff {
				return 4
			}
		}
		return 3
	}
	return 4
}

func toDataURI(data []byte) embedded {
	decodes.Add(1)
	f, why := sniff(data)
	if why != "" {
		return embedded{why: why}
	}
	cfg, err := decodeConfig(f, data)
	if err != nil || cfg.Width > decodeSideMax || cfg.Height > decodeSideMax {
		return embedded{why: "decode_failed"}
	}
	pixels := uint64(cfg.Width) * uint64(cfg.Height)
	if pixels > pixelMax {
		return embedded{why: "image_too_large"}
	}
	bpp := bytesPerPixel(cfg.ColorModel)
	if f == formatGIF {
		bpp = 4
	}
	if pixels*bpp > decodeAllocMax {
		return embedded{why: "decode_failed"}
	}
	orient := orientationOf(f, data)
	src, err := decodeImage(f, data)
	if err != nil {
		return embedded{why: "decode_failed"}
	}
	img := applyOrientation(toNRGBA(src), orient)
	for _, side := range []int{LongSide, LongSide * 3 / 4} {
		mime, out, why := encode(fit(img, side))
		if why != "" {
			return embedded{why: why}
		}
		uri := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(out)
		if len(uri) <= embedMax {
			return embedded{uri: uri}
		}
	}
	return embedded{why: "image_too_large"}
}

func toNRGBA(src image.Image) *image.NRGBA {
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

func resizeDimensions(w, h, nw, nh int) (int, int) {
	wr := float64(nw) / float64(w)
	hr := float64(nh) / float64(h)
	ratio := math.Min(wr, hr)
	return max(int(math.Round(float64(w)*ratio)), 1), max(int(math.Round(float64(h)*ratio)), 1)
}

func fit(img *image.NRGBA, side int) *image.NRGBA {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if max(w, h) <= side {
		return img
	}
	nw, nh := resizeDimensions(w, h, side, side)
	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Src, nil)
	return dst
}

func encode(img *image.NRGBA) (string, []byte, string) {
	var buf bytes.Buffer
	translucent := false
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] < 255 {
			translucent = true
			break
		}
	}
	if translucent {
		if png.Encode(&buf, img) != nil {
			return "", nil, "encode_failed"
		}
		return "image/png", buf.Bytes(), ""
	}
	if jpeg.Encode(&buf, img, &jpeg.Options{Quality: JPEGQuality}) != nil {
		return "", nil, "encode_failed"
	}
	return "image/jpeg", buf.Bytes(), ""
}

type orientation int

const (
	noTransforms orientation = iota
	flipHorizontal
	rotate180
	flipVertical
	rotate90FlipH
	rotate90
	rotate270FlipH
	rotate270
)

func orientationFromExif(v uint16) (orientation, bool) {
	if v > 255 {
		v = 255
	}
	switch v {
	case 1:
		return noTransforms, true
	case 2:
		return flipHorizontal, true
	case 3:
		return rotate180, true
	case 4:
		return flipVertical, true
	case 5:
		return rotate90FlipH, true
	case 6:
		return rotate90, true
	case 7:
		return rotate270FlipH, true
	case 8:
		return rotate270, true
	}
	return noTransforms, false
}

func orientationFromExifChunk(chunk []byte) orientation {
	if len(chunk) < 8 {
		return noTransforms
	}
	var bo binary.ByteOrder
	switch string(chunk[:4]) {
	case "II\x2a\x00":
		bo = binary.LittleEndian
	case "MM\x00\x2a":
		bo = binary.BigEndian
	default:
		return noTransforms
	}
	pos := uint64(bo.Uint32(chunk[4:8]))
	read := func(n uint64) ([]byte, bool) {
		if pos > uint64(len(chunk)) || uint64(len(chunk))-pos < n {
			return nil, false
		}
		b := chunk[pos : pos+n]
		pos += n
		return b, true
	}
	cnt, ok := read(2)
	if !ok {
		return noTransforms
	}
	entries := bo.Uint16(cnt)
	for e := 0; e < int(entries); e++ {
		ent, ok := read(12)
		if !ok {
			return noTransforms
		}
		tag, typ, count, value := bo.Uint16(ent[0:2]), bo.Uint16(ent[2:4]), bo.Uint32(ent[4:8]), bo.Uint16(ent[8:10])
		if tag == 0x112 && typ == 3 && count == 1 {
			o, ok := orientationFromExif(value)
			if !ok {
				return noTransforms
			}
			return o
		}
	}
	return noTransforms
}

func orientationOf(f format, b []byte) orientation {
	var chunk []byte
	switch f {
	case formatJPEG:
		chunk = jpegExif(b)
	case formatPNG:
		chunk = pngExif(b)
	case formatWebP:
		chunk = webpExif(b)
	case formatGIF:
	}
	if chunk == nil {
		return noTransforms
	}
	return orientationFromExifChunk(chunk)
}

func jpegExif(b []byte) []byte {
	var exif []byte
	i := 2
	for i+4 <= len(b) {
		if b[i] != 0xFF {
			return exif
		}
		marker := b[i+1]
		if marker == 0xFF {
			i++
			continue
		}
		if marker == 0xD8 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			i += 2
			continue
		}
		if marker == 0xDA || marker == 0xD9 {
			return exif
		}
		length := int(binary.BigEndian.Uint16(b[i+2 : i+4]))
		if length < 2 || i+2+length > len(b) {
			return exif
		}
		seg := b[i+4 : i+2+length]
		if marker == 0xE1 && len(seg) > 6 && string(seg[:6]) == "Exif\x00\x00" {
			exif = seg[6:]
		}
		i += 2 + length
	}
	return exif
}

func pngExif(b []byte) []byte {
	i := 8
	for i+8 <= len(b) {
		n := int(binary.BigEndian.Uint32(b[i : i+4]))
		typ := string(b[i+4 : i+8])
		if n < 0 || i+8+n > len(b) {
			return nil
		}
		switch typ {
		case "IDAT", "IEND":
			return nil
		case "eXIf":
			return b[i+8 : i+8+n]
		}
		i += 12 + n
	}
	return nil
}

func webpExif(b []byte) []byte {
	if len(b) < 30 || string(b[12:16]) != "VP8X" || b[20]&0x08 == 0 {
		return nil
	}
	i := 12
	for i+8 <= len(b) {
		typ := string(b[i : i+4])
		n := int(binary.LittleEndian.Uint32(b[i+4 : i+8]))
		if n < 0 || i+8+n > len(b) {
			return nil
		}
		if typ == "EXIF" {
			return b[i+8 : i+8+n]
		}
		i += 8 + n + n%2
	}
	return nil
}

func applyOrientation(img *image.NRGBA, o orientation) *image.NRGBA {
	switch o {
	case rotate90:
		return rotate(img, 90)
	case rotate180:
		return rotate(img, 180)
	case rotate270:
		return rotate(img, 270)
	case flipHorizontal:
		return flipH(img)
	case flipVertical:
		return flipV(img)
	case rotate90FlipH:
		return flipH(rotate(img, 90))
	case rotate270FlipH:
		return flipH(rotate(img, 270))
	case noTransforms:
	}
	return img
}

func rotate(img *image.NRGBA, deg int) *image.NRGBA {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	var dst *image.NRGBA
	if deg == 180 {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	} else {
		dst = image.NewNRGBA(image.Rect(0, 0, h, w))
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch deg {
			case 90:
				dx, dy = h-1-y, x
			case 180:
				dx, dy = w-1-x, h-1-y
			default:
				dx, dy = y, w-1-x
			}
			copy(dst.Pix[dst.PixOffset(dx, dy):dst.PixOffset(dx, dy)+4], img.Pix[img.PixOffset(x, y):img.PixOffset(x, y)+4])
		}
	}
	return dst
}

func flipH(img *image.NRGBA) *image.NRGBA {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			copy(dst.Pix[dst.PixOffset(w-1-x, y):dst.PixOffset(w-1-x, y)+4], img.Pix[img.PixOffset(x, y):img.PixOffset(x, y)+4])
		}
	}
	return dst
}

func flipV(img *image.NRGBA) *image.NRGBA {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		copy(dst.Pix[dst.PixOffset(0, h-1-y):dst.PixOffset(0, h-1-y)+4*w], img.Pix[img.PixOffset(0, y):img.PixOffset(0, y)+4*w])
	}
	return dst
}
