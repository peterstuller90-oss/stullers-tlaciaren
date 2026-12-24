package main

import (
	"bytes"
	"encoding/binary"
)

// ESC/P-R – jazyk, ktorým Epson EcoTank tlačiarne tlačia. Overené bajt po bajte
// proti výstupu oficiálneho Linux filtra Epson (model L3250 Series), 360 dpi.

type paper struct {
	W, H      int // celý papier v bodoch 360 dpi
	Top, Left int // začiatok tlačovej plochy (záporné = bez okrajov)
	AW, AH    int // tlačová plocha
}

var papers = map[string]paper{
	"A4":      {2976, 4209, 42, 42, 2892, 4125},
	"A5":      {2098, 2976, 42, 42, 2014, 2892},
	"A6":      {1488, 2098, 42, 42, 1404, 2014},
	"Letter":  {3060, 3960, 42, 42, 2976, 3876},
	"10x15":   {1440, 2160, 42, 42, 1356, 2076},
	"10x15bl": {1440, 2160, -42, -36, 1512, 2272},
}

var medias = map[string]byte{"plain": 0, "matte": 5, "glossy": 11}

func cmd(b *bytes.Buffer, c byte, name string, params []byte) {
	b.Write([]byte{0x1b, c})
	binary.Write(b, binary.LittleEndian, uint32(len(params)))
	b.WriteString(name)
	b.Write(params)
}

func escprHeader(p paper, media, quality byte, mono, uni bool) []byte {
	b := &bytes.Buffer{}
	b.WriteString("\x00\x00\x00\x1b\x01@EJL 1284.4\n@EJL     \n\x1b@")
	b.WriteString("\x1b(R\x08\x00\x00REMOTE1")
	b.WriteString("TI\x08\x00\x00\x07\x6c\x01\x01\x01\x01\x01")
	b.WriteString("JS\x04\x00\x00\x00\x00\x00")
	b.WriteString("JH\x0e\x00\x00\x00\x00\x00\x00\x00ESCPRLib")
	b.WriteString("HD\x03\x00\x00\x03\x04")
	b.WriteString("PP\x03\x00\x00\x01\xff")
	b.WriteString("\x1b\x00\x00\x00")
	b.WriteString("\x1b(R\x06\x00\x00ESCPR")
	q := make([]byte, 9)
	q[0], q[1] = media, quality
	if mono {
		q[2] = 1
	}
	cmd(b, 'q', "setq", q)
	j := &bytes.Buffer{}
	be := func(v any) { binary.Write(j, binary.BigEndian, v) }
	be(uint32(p.W))
	be(uint32(p.H))
	be(int16(p.Top))
	be(int16(p.Left))
	be(uint32(p.AW))
	be(uint32(p.AH))
	be(byte(0)) // 360 dpi
	if uni {
		be(byte(1)) // hlava tlačí len jedným smerom
	} else {
		be(byte(0))
	}
	cmd(b, 'j', "setj", j.Bytes())
	return b.Bytes()
}

func escprPageStart(more bool) []byte {
	b := &bytes.Buffer{}
	cmd(b, 'p', "sttp", nil)
	n := byte(0)
	if more {
		n = 1
	}
	cmd(b, 'p', "setn", []byte{n})
	return b.Bytes()
}

func escprPageEnd() []byte {
	b := &bytes.Buffer{}
	cmd(b, 'p', "endp", []byte{0})
	return b.Bytes()
}

func escprFooter() []byte {
	b := &bytes.Buffer{}
	cmd(b, 'j', "endj", nil)
	b.WriteString("\x1b@\x1b(R\x08\x00\x00REMOTE1JE\x01\x00\x00\x1b\x00\x00\x00")
	return b.Bytes()
}

// escprLine zakóduje riadok y; biele riadky vynechá.
func escprLine(b *bytes.Buffer, rgb []byte, y int, tmp []byte) {
	white := true
	for _, v := range rgb {
		if v != 0xff {
			white = false
			break
		}
	}
	if white {
		return
	}
	data, comp := rle(rgb, tmp[:0]), byte(1)
	if len(data) > len(rgb) {
		data, comp = rgb, 0
	}
	b.Write([]byte{0x1b, 'd'})
	binary.Write(b, binary.LittleEndian, uint32(7+len(data)))
	b.WriteString("dsnd")
	b.Write([]byte{0, 0, byte(y >> 8), byte(y), comp, byte(len(data) >> 8), byte(len(data))})
	b.Write(data)
}

func rle(s, out []byte) []byte {
	n := len(s) / 3
	eq := func(a, b int) bool {
		return s[a*3] == s[b*3] && s[a*3+1] == s[b*3+1] && s[a*3+2] == s[b*3+2]
	}
	for i := 0; i < n; {
		if i+1 < n && eq(i, i+1) {
			r := 2
			for i+r < n && r < 0x81 && eq(i+r-1, i+r) {
				r++
			}
			out = append(out, byte(0xff-r+2), s[i*3], s[i*3+1], s[i*3+2])
			i += r
			continue
		}
		r := 1
		for i+r+1 < n && r < 0x80 && !eq(i+r, i+r+1) {
			r++
		}
		out = append(out, byte(r-1))
		out = append(out, s[i*3:(i+r)*3]...)
		i += r
	}
	return out
}

// escprPage zoberie surové RGBA z canvasu.
func escprPage(rgba []byte, w, h int, mono bool) []byte {
	b := &bytes.Buffer{}
	line, tmp := make([]byte, w*3), make([]byte, 0, w*3+w)
	for y := 0; y < h; y++ {
		src := rgba[y*w*4 : (y+1)*w*4]
		for x := 0; x < w; x++ {
			r, g, bl := src[x*4], src[x*4+1], src[x*4+2]
			if mono {
				v := byte((299*int(r) + 587*int(g) + 114*int(bl) + 500) / 1000)
				r, g, bl = v, v, v
			}
			line[x*3], line[x*3+1], line[x*3+2] = r, g, bl
		}
		escprLine(b, line, y, tmp)
	}
	return b.Bytes()
}
