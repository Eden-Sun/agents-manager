package composer

import (
	"strconv"
	"strings"
)

type rgb [3]uint8

type Cell struct {
	Ch    rune
	Dim   bool
	Fg    bool
	FgRGB *rgb
	BgRGB *rgb
}

func StyledCells(row string) []Cell {
	var out []Cell
	var dim, fg bool
	var fgRGB, bgRGB *rgb
	it := []rune(row)
	for i := 0; i < len(it); i++ {
		c := it[i]
		if c != '\x1b' {
			if c != '\r' {
				out = append(out, Cell{Ch: c, Dim: dim, Fg: fg, FgRGB: fgRGB, BgRGB: bgRGB})
			}
			continue
		}
		if i+1 >= len(it) || it[i+1] != '[' {
			i++
			continue
		}
		i += 2
		var params []rune
		var fin rune
		for ; i < len(it); i++ {
			d := it[i]
			if d >= '@' && d <= '~' {
				fin = d
				break
			}
			params = append(params, d)
		}
		if fin != 'm' {
			continue
		}
		nums := strings.Split(string(params), ";")
		for j := 0; j < len(nums); j++ {
			switch n := nums[j]; {
			case n == "" || n == "0":
				dim, fg = false, false
				fgRGB, bgRGB = nil, nil
			case n == "2":
				dim = true
			case n == "22":
				dim = false
			case n == "39":
				fg = false
				fgRGB = nil
			case n == "49":
				bgRGB = nil
			case isBasicColor(n):
				fg = true
			case n == "38" || n == "48" || n == "58":
				isFg := n == "38"
				if isFg {
					fg = true
				}
				var rgbv *rgb
				switch next := nthOrEmpty(nums, j+1); next {
				case "2":
					r, okR := parseU8(nthOrEmpty(nums, j+2))
					g, okG := parseU8(nthOrEmpty(nums, j+3))
					b, okB := parseU8(nthOrEmpty(nums, j+4))
					if okR && okG && okB {
						rgbv = &rgb{r, g, b}
					}
				case "5":
					if v, ok := parseU8(nthOrEmpty(nums, j+2)); ok {
						x := xterm256RGB(v)
						rgbv = &x
					}
				}
				if n != "58" {
					if isFg {
						fgRGB = rgbv
					} else {
						bgRGB = rgbv
					}
				}
				switch nthOrEmpty(nums, j+1) {
				case "5":
					j += 2
				case "2":
					j += 4
				}
			}
		}
	}
	return out
}

func nthOrEmpty(nums []string, i int) string {
	if i < len(nums) {
		return nums[i]
	}
	return ""
}

func parseU8(s string) (uint8, bool) {
	v, err := strconv.ParseUint(s, 10, 8)
	return uint8(v), err == nil
}

func isBasicColor(n string) bool {
	v, err := strconv.ParseUint(n, 10, 8)
	return err == nil && (v >= 30 && v <= 37 || v >= 90 && v <= 97)
}

func xterm256RGB(n uint8) rgb {
	switch {
	case n <= 7:
		return [...]rgb{{0, 0, 0}, {128, 0, 0}, {0, 128, 0}, {128, 128, 0}, {0, 0, 128}, {128, 0, 128}, {0, 128, 128}, {192, 192, 192}}[n]
	case n <= 15:
		return [...]rgb{{128, 128, 128}, {255, 0, 0}, {0, 255, 0}, {255, 255, 0}, {0, 0, 255}, {255, 0, 255}, {0, 255, 255}, {255, 255, 255}}[n-8]
	case n <= 231:
		v := n - 16
		step := func(x uint8) uint8 {
			if x == 0 {
				return 0
			}
			return 55 + 40*x
		}
		return rgb{step(v / 36), step((v / 6) % 6), step(v % 6)}
	default:
		g := 8 + 10*(n-232)
		return rgb{g, g, g}
	}
}

func luma(c rgb) float32 {
	return 0.2126*float32(c[0]) + 0.7152*float32(c[1]) + 0.0722*float32(c[2])
}

func isHintCell(cell Cell, marker *Cell) bool {
	if cell.Dim {
		return true
	}
	var bg *rgb
	if cell.BgRGB != nil {
		bg = cell.BgRGB
	} else if marker != nil {
		bg = marker.BgRGB
	}
	if cell.FgRGB == nil || bg == nil || marker == nil || marker.FgRGB == nil {
		return false
	}
	bgL := luma(*bg)
	markerContrast := absF32(luma(*marker.FgRGB) - bgL)
	if markerContrast <= 1.1920929e-7 {
		return false
	}
	return absF32(luma(*cell.FgRGB)-bgL)/markerContrast < 0.6
}

func hintCell(kind string, cell Cell, marker *Cell) bool {
	return isHintCell(cell, marker) || (kind == "muse" && museIsHintCell(cell, marker))
}

func absF32(f float32) float32 {
	if f < 0 {
		return -f
	}
	return f
}

func StripANSI(row string) string {
	var b strings.Builder
	for _, c := range StyledCells(row) {
		b.WriteRune(c.Ch)
	}
	return b.String()
}

func Lines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	if strings.HasSuffix(s, "\n") {
		parts = parts[:len(parts)-1]
	}
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}
