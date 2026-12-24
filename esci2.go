package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// ESC/I-2 cez TCP 1865 – protokol, ktorým skenuje aj Epson Scan 2.
// Postup správ zodpovedá otvorenému ovládaču SANE „epsonds“ (L3250 Series).

type esci struct {
	c   net.Conn
	buf []byte
}

func (e *esci) packet() ([]byte, error) {
	e.c.SetReadDeadline(time.Now().Add(60 * time.Second))
	h := make([]byte, 12)
	if _, err := io.ReadFull(e.c, h); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(h[6:])
	if h[0] != 'I' || h[1] != 'S' || n > 16<<20 {
		return nil, errors.New("skener poslal neznámu odpoveď")
	}
	b := make([]byte, n)
	_, err := io.ReadFull(e.c, b)
	return b, err
}

func (e *esci) write(cmd uint16, data []byte, reply int) error {
	b := []byte{'I', 'S', byte(cmd >> 8), byte(cmd), 0, 12, 0, 0, 0, 0, 0, 0}
	n := len(data)
	if cmd>>8 == 0x20 {
		b = binary.BigEndian.AppendUint32(b, uint32(len(data)))
		b = binary.BigEndian.AppendUint32(b, uint32(reply))
		n += 8
	}
	binary.BigEndian.PutUint32(b[6:], uint32(n))
	e.c.SetWriteDeadline(time.Now().Add(15 * time.Second))
	_, err := e.c.Write(append(b, data...))
	return err
}

func (e *esci) read(n int) ([]byte, error) {
	for len(e.buf) < n {
		p, err := e.packet()
		if err != nil {
			return nil, err
		}
		if len(p) == 0 {
			return nil, io.ErrUnexpectedEOF
		}
		e.buf = append(e.buf, p...)
	}
	out := e.buf[:n:n]
	e.buf = e.buf[n:]
	return out, nil
}

var errBusy = errors.New("Skener je práve zaneprázdnený, skús to o chvíľu.")

func openESCI(ctx context.Context, ip string) (*esci, error) {
	c, err := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp4", net.JoinHostPort(ip, "1865"))
	if err != nil {
		return nil, err
	}
	e := &esci{c: c}
	if _, err = e.packet(); err != nil { // uvítacia správa
		c.Close()
		return nil, err
	}
	if err = e.write(0x2100, []byte("\x01\xa0\x04\x00\x00\x01\x2c"), 0); err == nil {
		var p []byte
		if p, err = e.packet(); err == nil && (len(p) == 0 || p[0] != 6) {
			err = errBusy
		}
	}
	if err == nil { // prepnutie do rozšíreného režimu
		if err = e.write(0x2000, []byte("\x1cX"), 1); err == nil {
			var p []byte
			if p, err = e.read(1); err == nil && p[0] != 6 {
				err = errBusy
			}
		}
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return e, nil
}

func (e *esci) close() {
	e.write(0x2101, nil, 0)
	e.c.Close()
}

// cmd pošle príkaz a vráti hlavičku (52 B parametrov) a dáta.
func (e *esci) cmd(name string, payload []byte) (head, data []byte, err error) {
	e.buf = nil
	h := fmt.Sprintf("%-4sx%07x", name, len(payload))
	reply := 64
	if len(payload) > 0 {
		reply = 0
	}
	if err = e.write(0x2000, []byte(h), reply); err != nil {
		return
	}
	if len(payload) > 0 {
		if _, err = e.packet(); err != nil { // prázdne potvrdenie hlavičky
			return
		}
		if err = e.write(0x2000, payload, 64); err != nil {
			return
		}
	}
	b, err := e.read(64)
	if err != nil {
		return nil, nil, err
	}
	if string(b[:4]) != fmt.Sprintf("%-4s", name) || b[4] != 'x' {
		return nil, nil, fmt.Errorf("skener nepozná príkaz %s", name)
	}
	n, err := strconv.ParseUint(string(b[5:12]), 16, 32)
	if err != nil {
		return nil, nil, errors.New("skener poslal neznámu odpoveď")
	}
	head = b[12:]
	if n > 0 {
		if err = e.write(0x2000, nil, int(n)); err != nil {
			return
		}
		data, err = e.read(int(n))
	}
	return
}

func (e *esci) ready(name string, payload []byte) (h, d []byte, err error) {
	for i := 0; ; i++ {
		h, d, err = e.cmd(name, payload)
		if err != nil || !bytes.Contains(h, []byte("#nrdBUSY")) {
			return
		}
		if i == 5 {
			return nil, nil, errBusy
		}
		time.Sleep(2 * time.Second)
	}
}

var (
	reRes  = regexp.MustCompile(`#RSMLIST((?:i\d{7}|d\d{3})+)`)
	reRang = regexp.MustCompile(`#RSMRANG(i\d{7}|d\d{3})(i\d{7}|d\d{3})`)
	reNum  = regexp.MustCompile(`i\d{7}|d\d{3}`)
	reErr  = regexp.MustCompile(`#err(ADF|FB |TPU)?([A-Z ]{3,4})`)
)

func esciCaps(ctx context.Context, ip string) (*scanner, error) {
	e, err := openESCI(ctx, ip)
	if err != nil {
		return nil, err
	}
	defer e.close()
	h, info, err := e.ready("INFO", nil)
	if err != nil {
		return nil, err
	}
	s := &scanner{Proto: "esci2", URL: ip, MaxW: 8500, MaxH: 11700, Color: "C024", Gray: "M008", Format: "JPG"}
	info = append(h, info...)
	// plocha skla je v stotinách palca: AREA<šírka><výška>
	if m := regexp.MustCompile(`#FB AREA(i\d{7}|d\d{3})(i\d{7}|d\d{3})`).FindSubmatch(info); m != nil {
		w, _ := strconv.Atoi(string(m[1][1:]))
		ht, _ := strconv.Atoi(string(m[2][1:]))
		if w >= 800 && w <= 1300 && ht >= 1100 && ht <= 1800 {
			s.MaxW, s.MaxH = w*10, ht*10
		}
	}
	h, res, err := e.ready("CAPA", nil)
	if err == nil {
		res = append(h, res...)
		if !bytes.Contains(res, []byte("#RSM")) {
			if h, more, err := e.ready("RESA", nil); err == nil {
				res = append(append(res, h...), more...)
			}
		}
		all := map[int]bool{}
		if m := reRes.FindSubmatch(res); m != nil {
			for _, v := range reNum.FindAll(m[1], -1) {
				n, _ := strconv.Atoi(string(v[1:]))
				all[n] = true
			}
		} else if m := reRang.FindSubmatch(res); m != nil {
			lo, _ := strconv.Atoi(string(m[1][1:]))
			hi, _ := strconv.Atoi(string(m[2][1:]))
			for _, n := range []int{150, 200, 300, 600, 1200} {
				all[n] = n >= lo && n <= hi
			}
		}
		for n, ok := range all {
			if ok && n >= 100 && n <= 1200 {
				s.Res = append(s.Res, n)
			}
		}
		sort.Ints(s.Res)
	}
	if len(s.Res) == 0 {
		s.Res = []int{300, 600}
	}
	e.cmd("FIN", nil)
	return s, nil
}

func esciParams(dpi, w, h int, gray bool) []byte {
	b := &bytes.Buffer{}
	b.WriteString("#FB ")
	if gray {
		b.WriteString("#COLM008")
	} else {
		b.WriteString("#COLC024")
	}
	b.WriteString("#FMTJPG #JPGd090#GMMUG18")
	if dpi > 999 {
		fmt.Fprintf(b, "#RSMi%07d#RSSi%07d", dpi, dpi)
	} else {
		fmt.Fprintf(b, "#RSMd%03d#RSSd%03d", dpi, dpi)
	}
	fmt.Fprintf(b, "#BSZi1048576#ACQi%07di%07di%07di%07d", 0, 0, w*dpi/1000/8*8, h*dpi/1000)
	lut := make([]byte, 256)
	for i := range lut {
		lut[i] = byte(i)
	}
	ch := []string{"RED ", "GRN ", "BLU "}
	if gray {
		ch = []string{"MONO"}
	}
	for _, c := range ch {
		b.WriteString("#GMT" + c + "h100")
		b.Write(lut)
	}
	return b.Bytes()
}

func esciScan(ctx context.Context, s *scanner, dpi, w, h int, gray bool) ([]byte, error) {
	e, err := openESCI(ctx, s.URL)
	if err != nil {
		return nil, err
	}
	defer e.close()
	stop := context.AfterFunc(ctx, func() { e.c.SetReadDeadline(time.Now()) })
	defer stop()
	if _, _, err = e.ready("INFO", nil); err != nil {
		return nil, err
	}
	hd, _, err := e.ready("PARA", esciParams(dpi, w, h, gray))
	if err != nil {
		return nil, err
	}
	if bytes.Contains(hd, []byte("#parFAIL")) || bytes.Contains(hd, []byte("#parLOST")) {
		return nil, errors.New("Skener nepodporuje toto nastavenie. Skús iné rozlíšenie.")
	}
	if _, _, err = e.ready("TRDT", nil); err != nil {
		return nil, err
	}
	var img []byte
	for {
		hd, d, err := e.cmd("IMG", nil)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		img = append(img, d...)
		if m := reErr.FindSubmatch(hd); m != nil {
			e.cmd("FIN", nil)
			switch string(bytes.TrimSpace(m[2])) {
			case "OPN":
				return nil, errors.New("Skener hlási otvorený kryt.")
			case "PJ":
				return nil, errors.New("Skener hlási zaseknutý papier.")
			}
			return nil, errors.New("Skener nahlásil chybu a skenovanie prerušil.")
		}
		if bytes.Contains(hd, []byte("#atnCAN")) {
			e.cmd("CAN", nil)
			return nil, errors.New("Skenovanie bolo zrušené na tlačiarni.")
		}
		if bytes.Contains(hd, []byte("#pen")) || bytes.Contains(hd, []byte("#lftd000")) {
			break
		}
		if len(img) > 300<<20 {
			return nil, errors.New("sken je príliš veľký")
		}
		if len(d) == 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	e.cmd("FIN", nil)
	if i := bytes.Index(img, []byte{0xff, 0xd8, 0xff}); i >= 0 {
		return img[i:], nil
	}
	return nil, errors.New("Skener neposlal obrázok.")
}
