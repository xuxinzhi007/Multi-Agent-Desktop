package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"unicode/utf16"
)

const (
	biRGB       = 0
	biBitfields = 3
)

// clipboardDIBToPNG 把 Windows 剪贴板里的 CF_DIB / CF_DIBV5 转成 PNG。
// 截图工具常见的是 24/32 位、底朝上的 BI_RGB（或 32 位 BI_BITFIELDS）。
func clipboardDIBToPNG(dib []byte) ([]byte, error) {
	if len(dib) < 40 {
		return nil, fmt.Errorf("dib too short")
	}
	biSize := binary.LittleEndian.Uint32(dib[0:4])
	if biSize < 40 || int(biSize) > len(dib) {
		return nil, fmt.Errorf("bad dib header size %d", biSize)
	}
	width := int(int32(binary.LittleEndian.Uint32(dib[4:8])))
	heightRaw := int32(binary.LittleEndian.Uint32(dib[8:12]))
	bitCount := binary.LittleEndian.Uint16(dib[14:16])
	compression := binary.LittleEndian.Uint32(dib[16:20])

	topDown := false
	height := int(heightRaw)
	if heightRaw < 0 {
		topDown = true
		height = int(-heightRaw)
	}
	if width <= 0 || height <= 0 || width > 16384 || height > 16384 {
		return nil, fmt.Errorf("bad dib size %dx%d", width, height)
	}

	offset := int(biSize)
	// BITMAPINFOHEADER (40 字节) 后面才跟掩码；V4/V5 把头里的掩码已经算进 biSize。
	if compression == biBitfields && biSize == 40 {
		offset += 12
	} else if compression != biRGB && compression != biBitfields {
		return nil, fmt.Errorf("unsupported dib compression %d", compression)
	}
	if offset > len(dib) {
		return nil, fmt.Errorf("dib data missing")
	}
	if bitCount != 24 && bitCount != 32 {
		return nil, fmt.Errorf("unsupported bit count %d", bitCount)
	}

	stride := ((width*int(bitCount) + 31) / 32) * 4
	if offset+stride*height > len(dib) {
		return nil, fmt.Errorf("dib pixels truncated")
	}

	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	pixels := dib[offset:]
	for y := 0; y < height; y++ {
		srcY := y
		if !topDown {
			srcY = height - 1 - y
		}
		row := pixels[srcY*stride:]
		for x := 0; x < width; x++ {
			switch bitCount {
			case 32:
				i := x * 4
				b, g, r, a := row[i], row[i+1], row[i+2], row[i+3]
				// 不少截图 DIB 把保留字节写成 0，按透明会得到一张全空图。
				if a == 0 {
					a = 255
				}
				img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: a})
			case 24:
				i := x * 3
				img.SetNRGBA(x, y, color.NRGBA{R: row[i+2], G: row[i+1], B: row[i], A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func parseHDROPPaths(data []byte) []string {
	if len(data) < 20 {
		return nil
	}
	pFiles := binary.LittleEndian.Uint32(data[0:4])
	fWide := binary.LittleEndian.Uint32(data[16:20]) != 0
	if int(pFiles) >= len(data) {
		return nil
	}
	rest := data[pFiles:]
	var paths []string
	if fWide {
		n := len(rest) / 2
		u := make([]uint16, n)
		for i := 0; i < n; i++ {
			u[i] = binary.LittleEndian.Uint16(rest[i*2 : i*2+2])
		}
		start := 0
		for i, c := range u {
			if c != 0 {
				continue
			}
			if i == start {
				break
			}
			paths = append(paths, string(utf16.Decode(u[start:i])))
			start = i + 1
		}
		return paths
	}
	start := 0
	for i, c := range rest {
		if c != 0 {
			continue
		}
		if i == start {
			break
		}
		paths = append(paths, string(rest[start:i]))
		start = i + 1
	}
	return paths
}
