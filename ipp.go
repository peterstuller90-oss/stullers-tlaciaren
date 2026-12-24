package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

// Tlačiareň používa vlastný (self-signed) certifikát, preto sa neoveruje.
// Adresy sú obmedzené na lokálnu sieť (pozri okIP).
var devClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 2500 * time.Millisecond}).DialContext,
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS10},
		DisableKeepAlives:     true,
		ExpectContinueTimeout: time.Second,
	},
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.URL.Hostname() != via[0].URL.Hostname() || len(via) > 3 {
			return errors.New("presmerovanie mimo tlačiarne")
		}
		return nil
	},
}

type ippAttrs map[string][]any

func (a ippAttrs) str(k string) string {
	if v := a[k]; len(v) > 0 {
		if s, ok := v[0].(string); ok {
			return s
		}
	}
	return ""
}
func (a ippAttrs) strs(k string) []string {
	out := []string{}
	for _, v := range a[k] {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
func (a ippAttrs) ints(k string) []int {
	out := []int{}
	for _, v := range a[k] {
		if s, ok := v.(int); ok {
			out = append(out, s)
		}
	}
	return out
}

type ippReq struct{ bytes.Buffer }

func newIPP(op uint16, uri string) *ippReq {
	r := &ippReq{}
	r.Write([]byte{1, 1})
	binary.Write(r, binary.BigEndian, op)
	binary.Write(r, binary.BigEndian, uint32(1))
	r.WriteByte(1)
	r.attr(0x47, "attributes-charset", "utf-8")
	r.attr(0x48, "attributes-natural-language", "en")
	r.attr(0x45, "printer-uri", uri)
	return r
}
func (r *ippReq) attr(tag byte, name string, vals ...string) {
	for i, v := range vals {
		n := name
		if i > 0 {
			n = ""
		}
		r.WriteByte(tag)
		binary.Write(r, binary.BigEndian, uint16(len(n)))
		r.WriteString(n)
		binary.Write(r, binary.BigEndian, uint16(len(v)))
		r.WriteString(v)
	}
}
func (r *ippReq) integer(name string, v int) {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(v))
	r.attr(0x21, name, string(b[:]))
}

func parseIPP(rd io.Reader) (uint16, ippAttrs, error) {
	b, err := io.ReadAll(io.LimitReader(rd, 4<<20))
	if err != nil {
		return 0, nil, err
	}
	if len(b) < 9 {
		return 0, nil, errors.New("neplatná IPP odpoveď")
	}
	status := binary.BigEndian.Uint16(b[2:])
	a := ippAttrs{}
	p, name, depth := 8, "", 0
	for p < len(b) {
		tag := b[p]
		p++
		if tag == 3 {
			break
		}
		if tag < 0x10 {
			continue
		}
		var f [2][]byte
		for i := range f {
			if p+2 > len(b) {
				return status, a, errors.New("skrátená IPP odpoveď")
			}
			n := int(binary.BigEndian.Uint16(b[p:]))
			p += 2
			if p+n > len(b) {
				return status, a, errors.New("skrátená IPP odpoveď")
			}
			f[i] = b[p : p+n]
			p += n
		}
		if tag == 0x37 { // koniec kolekcie
			depth--
			continue
		}
		if depth == 0 && len(f[0]) > 0 {
			name = string(f[0])
		}
		if tag == 0x34 {
			depth++
			continue
		}
		if depth > 0 {
			continue
		}
		switch {
		case (tag == 0x21 || tag == 0x23) && len(f[1]) == 4:
			a[name] = append(a[name], int(int32(binary.BigEndian.Uint32(f[1]))))
		case (tag == 0x35 || tag == 0x36) && len(f[1]) >= 2: // text s jazykom
			l := int(binary.BigEndian.Uint16(f[1]))
			if 4+l <= len(f[1]) {
				a[name] = append(a[name], string(f[1][4+l:]))
			}
		case tag >= 0x40:
			a[name] = append(a[name], string(f[1]))
		}
	}
	return status, a, nil
}

type endpoint struct {
	URL string `json:"url"` // http(s)://ip:631/ipp/print
}

func (e endpoint) ippURI() string {
	u, _ := url.Parse(e.URL)
	s := "ipp"
	if u.Scheme == "https" {
		s = "ipps"
	}
	return s + "://" + u.Host + u.Path
}

func (e endpoint) do(ctx context.Context, head []byte, doc io.Reader, docLen int64) (ippAttrs, error) {
	body := io.MultiReader(bytes.NewReader(head), bytes.NewReader([]byte{3}))
	n := int64(len(head) + 1)
	if doc != nil {
		body = io.MultiReader(body, doc)
		n += docLen
	}
	rq, err := http.NewRequestWithContext(ctx, "POST", e.URL, body)
	if err != nil {
		return nil, err
	}
	rq.ContentLength = n
	rq.Header.Set("Content-Type", "application/ipp")
	rs, err := devClient.Do(rq)
	if err != nil {
		return nil, err
	}
	defer rs.Body.Close()
	if rs.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", rs.StatusCode)
	}
	st, a, err := parseIPP(rs.Body)
	if err != nil {
		return nil, err
	}
	if st >= 0x0400 {
		return a, ippError(st)
	}
	return a, nil
}

type ippError uint16

func (e ippError) Error() string {
	switch uint16(e) {
	case 0x0507:
		return "tlačiareň je zaneprázdnená"
	case 0x0506:
		return "tlačiareň teraz neprijíma úlohy"
	case 0x040a:
		return "tlačiareň nepodporuje tento formát dát"
	}
	return fmt.Sprintf("tlačiareň odmietla požiadavku (IPP 0x%04x)", uint16(e))
}

func (e endpoint) attributes(ctx context.Context) (ippAttrs, error) {
	r := newIPP(0x000B, e.ippURI())
	r.attr(0x44, "requested-attributes", "printer-make-and-model", "printer-name", "printer-uuid", "printer-info", "printer-state",
		"printer-state-reasons", "marker-names", "marker-levels", "marker-colors", "document-format-supported", "printer-is-accepting-jobs", "queued-job-count")
	return e.do(ctx, r.Bytes(), nil, 0)
}

// findIPP vyskúša obvyklé adresy IPP služby na danej IP.
func findIPP(ctx context.Context, ip, port string) (endpoint, ippAttrs, error) {
	var last error
	for _, scheme := range []string{"http", "https"} {
		for _, p := range []string{"/ipp/print", "/Epson_IPP_Printer"} {
			e := endpoint{scheme + "://" + net.JoinHostPort(ip, port) + p}
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			a, err := e.attributes(c)
			cancel()
			if err == nil && (a.str("printer-make-and-model") != "" || len(a.ints("printer-state")) > 0) {
				return e, a, nil
			}
			if err == nil {
				err = errors.New("zariadenie nie je tlačiareň")
			}
			last = err
			var ne *net.OpError
			if errors.As(err, &ne) && ne.Op == "dial" {
				return endpoint{}, nil, err
			}
		}
	}
	return endpoint{}, nil, last
}
