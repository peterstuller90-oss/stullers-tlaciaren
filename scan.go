package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

type scanner struct {
	Proto  string `json:"proto"` // escl | wsd
	URL    string `json:"url"`
	Res    []int  `json:"res"`
	Format string `json:"format"`
	MaxW   int    `json:"maxW"` // tisíciny palca
	MaxH   int    `json:"maxH"`
	Gray   string `json:"gray"`
	Color  string `json:"color"`
}

type node struct {
	XMLName xml.Name
	Text    string `xml:",chardata"`
	Kids    []node `xml:",any"`
}

func (n *node) walk(f func(*node)) {
	f(n)
	for i := range n.Kids {
		n.Kids[i].walk(f)
	}
}
func (n *node) all(name string) (out []*node) {
	n.walk(func(x *node) {
		if x.XMLName.Local == name {
			out = append(out, x)
		}
	})
	return
}
func (n *node) first(name string) *node {
	if a := n.all(name); len(a) > 0 {
		return a[0]
	}
	return nil
}
func (n *node) val(name string) string {
	if x := n.first(name); x != nil {
		return strings.TrimSpace(x.Text)
	}
	return ""
}
func (n *node) num(name string) int {
	v, _ := strconv.Atoi(n.val(name))
	return v
}

func intSet(ns []*node) []int {
	m := map[int]bool{}
	for _, x := range ns {
		if v, err := strconv.Atoi(strings.TrimSpace(x.Text)); err == nil && v > 0 {
			m[v] = true
		}
	}
	out := []int{}
	for v := range m {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

func httpDo(ctx context.Context, method, u, ctype string, body []byte) (*http.Response, []byte, error) {
	rq, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	if ctype != "" {
		rq.Header.Set("Content-Type", ctype)
	}
	rq.Header.Set("Cache-Control", "no-cache")
	rq.Header.Set("Pragma", "no-cache")
	rq.Header.Set("User-Agent", "WSDAPI")
	rs, err := devClient.Do(rq)
	if err != nil {
		return nil, nil, err
	}
	defer rs.Body.Close()
	b, err := io.ReadAll(io.LimitReader(rs.Body, 400<<20))
	return rs, b, err
}

func findScanner(ctx context.Context, ip string, wsdXAddr string) (*scanner, error) {
	for _, base := range []string{"http://" + ip + "/eSCL", "https://" + ip + "/eSCL"} {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		rs, b, err := httpDo(c, "GET", base+"/ScannerCapabilities", "", nil)
		cancel()
		if err == nil && rs.StatusCode == 200 {
			if s := parseESCL(b); s != nil {
				s.URL = base
				return s, nil
			}
		}
	}
	if s, err := esciCaps(ctx, ip); err == nil {
		return s, nil
	} else if errors.Is(err, errBusy) {
		return nil, err
	}
	addrs := probeWSD(ctx, ip)
	if wsdXAddr != "" {
		addrs = append([]string{wsdXAddr}, addrs...)
	}
	// záložné adresy, keby firewall zahodil odpoveď na UDP dopyt
	addrs = append(addrs, "http://"+ip+"/WSD/DEVICE", "http://"+ip+":5357/WSD/DEVICE")
	seen := map[string]bool{}
	for _, a := range addrs {
		if seen[a] {
			continue
		}
		seen[a] = true
		for _, ep := range wsdScanEndpoints(ctx, ip, a) {
			if s := wsdCaps(ctx, ep); s != nil {
				return s, nil
			}
		}
	}
	return nil, errors.New("Tlačiareň cez sieť neponúkla skenovanie. Skontroluj, že je zapnutá a nesvieti chyba.")
}

/* ---------- eSCL (AirScan) ---------- */

func parseESCL(b []byte) *scanner {
	var n node
	if xml.Unmarshal(b, &n) != nil || n.XMLName.Local != "ScannerCapabilities" {
		return nil
	}
	in := n.first("PlatenInputCaps")
	if in == nil {
		return nil
	}
	s := &scanner{Proto: "escl", Format: "image/jpeg", Gray: "Grayscale8", Color: "RGB24"}
	s.MaxW, s.MaxH = in.num("MaxWidth")*1000/300, in.num("MaxHeight")*1000/300
	s.Res = intSet(in.all("XResolution"))
	if len(s.Res) == 0 {
		lo, hi := 100, 600
		if r := in.first("XResolutionRange"); r != nil {
			lo, hi = r.num("Min"), r.num("Max")
		}
		for _, v := range []int{100, 200, 300, 600, 1200} {
			if v >= lo && v <= hi {
				s.Res = append(s.Res, v)
			}
		}
	}
	return s
}

func esclScan(ctx context.Context, s *scanner, dpi, w, h int, gray bool) ([]byte, error) {
	mode := s.Color
	if gray {
		mode = s.Gray
	}
	x := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><scan:ScanSettings xmlns:scan="http://schemas.hp.com/imaging/escl/2011/05/03" xmlns:pwg="http://www.pwg.org/schemas/2010/12/sm"><pwg:Version>2.0</pwg:Version><pwg:ScanRegions><pwg:ScanRegion><pwg:ContentRegionUnits>escl:ThreeHundredthsOfInches</pwg:ContentRegionUnits><pwg:XOffset>0</pwg:XOffset><pwg:YOffset>0</pwg:YOffset><pwg:Width>%d</pwg:Width><pwg:Height>%d</pwg:Height></pwg:ScanRegion></pwg:ScanRegions><pwg:InputSource>Platen</pwg:InputSource><scan:ColorMode>%s</scan:ColorMode><pwg:DocumentFormat>image/jpeg</pwg:DocumentFormat><scan:DocumentFormatExt>image/jpeg</scan:DocumentFormatExt><scan:XResolution>%d</scan:XResolution><scan:YResolution>%d</scan:YResolution></scan:ScanSettings>`, w*300/1000, h*300/1000, mode, dpi, dpi)
	rs, _, err := httpDo(ctx, "POST", s.URL+"/ScanJobs", "text/xml", []byte(x))
	if err != nil {
		return nil, err
	}
	if rs.StatusCode == 503 || rs.StatusCode == 409 {
		return nil, errors.New("Skener je zaneprázdnený, skús to o chvíľu.")
	}
	loc, err := url.Parse(rs.Header.Get("Location"))
	if rs.StatusCode != 201 || err != nil || loc.Path == "" {
		return nil, fmt.Errorf("skener odmietol úlohu (HTTP %d)", rs.StatusCode)
	}
	base, _ := url.Parse(s.URL)
	base.Path = strings.TrimSuffix(loc.Path, "/")
	job := base.String()
	done := false
	defer func() {
		if !done {
			c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			httpDo(c, "DELETE", job, "", nil)
		}
	}()
	for {
		rs, b, err := httpDo(ctx, "GET", job+"/NextDocument", "", nil)
		if err != nil {
			return nil, err
		}
		if rs.StatusCode == 200 {
			done = true
			return b, nil
		}
		if rs.StatusCode != 503 {
			return nil, fmt.Errorf("skenovanie zlyhalo (HTTP %d)", rs.StatusCode)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

/* ---------- WSD (WS-Scan) ---------- */

const (
	nsAddr = "http://schemas.xmlsoap.org/ws/2004/08/addressing"
	nsScan = "http://schemas.microsoft.com/windows/2006/08/wdp/scan"
)

func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func soap(to, action, body string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?><soap:Envelope xmlns:soap="http://www.w3.org/2003/05/soap-envelope" xmlns:wsa="` + nsAddr + `" xmlns:sca="` + nsScan + `"><soap:Header><wsa:MessageID>` + uuid() + `</wsa:MessageID><wsa:To>` + esc(to) + `</wsa:To><wsa:ReplyTo><wsa:Address>` + nsAddr + `/role/anonymous</wsa:Address></wsa:ReplyTo><wsa:Action>` + action + `</wsa:Action></soap:Header><soap:Body>` + body + `</soap:Body></soap:Envelope>`)
}

func esc(s string) string {
	b := &bytes.Buffer{}
	xml.EscapeText(b, []byte(s))
	return b.String()
}

// probeWSD pošle WS-Discovery dopyt priamo tlačiarni aj do multicastu
// a vráti adresy zariadenia, ktoré odpovedalo z danej IP.
func probeWSD(ctx context.Context, ip string) []string {
	msg := []byte(`<?xml version="1.0"?><soap:Envelope xmlns:wsa="` + nsAddr + `" xmlns:wsd="http://schemas.xmlsoap.org/ws/2005/04/discovery" xmlns:soap="http://www.w3.org/2003/05/soap-envelope" xmlns:wsdp="http://schemas.xmlsoap.org/ws/2006/02/devprof"><soap:Header><wsa:Action>http://schemas.xmlsoap.org/ws/2005/04/discovery/Probe</wsa:Action><wsa:MessageID>` + uuid() + `</wsa:MessageID><wsa:To>urn:schemas-xmlsoap-org:ws:2005:04:discovery</wsa:To></soap:Header><soap:Body><wsd:Probe><wsd:Types>wsdp:Device</wsd:Types></wsd:Probe></soap:Body></soap:Envelope>`)
	c, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil
	}
	defer c.Close()
	target := net.ParseIP(ip)
	send := func() {
		c.WriteToUDP(msg, &net.UDPAddr{IP: target, Port: 3702})
		c.WriteToUDP(msg, &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 3702})
	}
	buf := make([]byte, 65536)
	for try := 0; try < 3 && ctx.Err() == nil; try++ {
		send()
		c.SetReadDeadline(time.Now().Add(1200 * time.Millisecond))
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				break
			}
			if !from.IP.Equal(target) {
				continue
			}
			var x node
			if xml.Unmarshal(buf[:n], &x) != nil {
				continue
			}
			if v := x.val("XAddrs"); v != "" {
				return sameHost(strings.Fields(v), ip)
			}
		}
	}
	return nil
}

// sameHost prepíše hostiteľa v adresách na známu IP (tlačiareň ich vie uviesť aj ako IPv6 či názov).
func sameHost(us []string, ip string) (out []string) {
	for _, s := range us {
		u, err := url.Parse(strings.TrimSpace(s))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		if p := u.Port(); p != "" {
			u.Host = net.JoinHostPort(ip, p)
		} else {
			u.Host = ip
		}
		out = append(out, u.String())
	}
	return
}

func wsdScanEndpoints(ctx context.Context, ip, dev string) (out []string) {
	c, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	rs, b, err := httpDo(c, "POST", dev, "application/soap+xml", soap(dev, "http://schemas.xmlsoap.org/ws/2004/09/transfer/Get", ""))
	if err != nil || rs.StatusCode != 200 {
		return nil
	}
	var x node
	if xml.Unmarshal(b, &x) != nil {
		return nil
	}
	for _, h := range x.all("Hosted") {
		if !strings.Contains(h.val("Types"), "ScannerServiceType") {
			continue
		}
		for _, e := range h.all("EndpointReference") {
			out = append(out, sameHost([]string{e.val("Address")}, ip)...)
		}
	}
	return
}

func wsdCall(ctx context.Context, ep, action, body string) (*http.Response, []byte, error) {
	rs, b, err := httpDo(ctx, "POST", ep, "application/soap+xml", soap(ep, nsScan+"/"+action, body))
	if err != nil {
		return nil, nil, err
	}
	if rs.StatusCode != 200 {
		var x node
		code := fmt.Sprintf("HTTP %d", rs.StatusCode)
		if xml.Unmarshal(b, &x) == nil {
			if f := x.first("Subcode"); f != nil && f.val("Value") != "" {
				code = f.val("Value")
				if i := strings.LastIndex(code, ":"); i >= 0 {
					code = code[i+1:]
				}
			}
		}
		return rs, b, wsdError(code)
	}
	return rs, b, nil
}

type wsdError string

func (e wsdError) Error() string {
	switch string(e) {
	case "ServerErrorNotAcceptingJobs":
		return "Skener teraz neprijíma úlohy – možno práve tlačí alebo skenuje."
	case "ServerErrorTemporaryError":
		return "Skener je dočasne zaneprázdnený, skús to o chvíľu."
	}
	return "Skener odmietol požiadavku (" + string(e) + ")."
}

func wsdCaps(ctx context.Context, ep string) *scanner {
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	_, b, err := wsdCall(c, ep, "GetScannerElements", `<sca:GetScannerElementsRequest><sca:RequestedElements><sca:Name>sca:ScannerConfiguration</sca:Name></sca:RequestedElements></sca:GetScannerElementsRequest>`)
	if err != nil {
		return nil
	}
	var x node
	if xml.Unmarshal(b, &x) != nil {
		return nil
	}
	pl := x.first("Platen")
	if pl == nil {
		return nil
	}
	s := &scanner{Proto: "wsd", URL: ep, MaxW: 8500, MaxH: 11700}
	if m := pl.first("PlatenMaximumSize"); m != nil && m.num("Width") > 0 {
		s.MaxW, s.MaxH = m.num("Width"), m.num("Height")
	}
	if r := pl.first("PlatenResolutions"); r != nil {
		if w := r.first("Widths"); w != nil {
			s.Res = intSet(w.all("Width"))
		}
	}
	if len(s.Res) == 0 {
		s.Res = []int{300}
	}
	for _, f := range []string{"jfif", "exif", "png", "dib"} {
		for _, v := range x.all("FormatValue") {
			if s.Format == "" && strings.EqualFold(strings.TrimSpace(v.Text), f) {
				s.Format = strings.TrimSpace(v.Text)
			}
		}
	}
	if s.Format == "" {
		s.Format = "jfif"
	}
	for _, v := range pl.all("ColorEntry") {
		switch t := strings.TrimSpace(v.Text); t {
		case "RGB24":
			s.Color = t
		case "Grayscale8":
			s.Gray = t
		}
	}
	if s.Color == "" {
		s.Color = "RGB24"
	}
	if s.Gray == "" {
		s.Gray = s.Color
	}
	return s
}

func wsdScan(ctx context.Context, s *scanner, dpi, w, h int, gray bool) ([]byte, error) {
	mode := s.Color
	if gray {
		mode = s.Gray
	}
	body := fmt.Sprintf(`<sca:CreateScanJobRequest><sca:ScanTicket><sca:JobDescription><sca:JobName>Tlac a sken</sca:JobName><sca:JobOriginatingUserName>epson-tlac</sca:JobOriginatingUserName><sca:JobInformation>epson-tlac</sca:JobInformation></sca:JobDescription><sca:DocumentParameters><sca:Format>%s</sca:Format><sca:ImagesToTransfer>1</sca:ImagesToTransfer><sca:InputSize><sca:InputMediaSize><sca:Width>%d</sca:Width><sca:Height>%d</sca:Height></sca:InputMediaSize></sca:InputSize><sca:InputSource>Platen</sca:InputSource><sca:MediaSides><sca:MediaFront><sca:ColorProcessing>%s</sca:ColorProcessing><sca:Resolution><sca:Width>%d</sca:Width><sca:Height>%d</sca:Height></sca:Resolution><sca:ScanRegion><sca:ScanRegionXOffset>0</sca:ScanRegionXOffset><sca:ScanRegionYOffset>0</sca:ScanRegionYOffset><sca:ScanRegionWidth>%d</sca:ScanRegionWidth><sca:ScanRegionHeight>%d</sca:ScanRegionHeight></sca:ScanRegion></sca:MediaFront></sca:MediaSides></sca:DocumentParameters></sca:ScanTicket></sca:CreateScanJobRequest>`,
		esc(s.Format), w, h, mode, dpi, dpi, w, h)
	var b []byte
	var err error
	for try := 0; ; try++ {
		_, b, err = wsdCall(ctx, s.URL, "CreateScanJob", body)
		var we wsdError
		if err == nil || !errors.As(err, &we) || try >= 20 ||
			(we != "ServerErrorTemporaryError" && we != "ServerErrorNotAcceptingJobs") {
			break
		}
		select { // lampa sa zahrieva / kalibrácia
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if err != nil {
		return nil, err
	}
	var x node
	if err := xml.Unmarshal(b, &x); err != nil {
		return nil, err
	}
	id, tok := x.val("JobId"), x.val("JobToken")
	if id == "" {
		return nil, errors.New("skener nevrátil číslo úlohy")
	}
	done := false
	defer func() {
		if !done {
			c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			wsdCall(c, s.URL, "CancelJob", `<sca:CancelJobRequest><sca:JobId>`+esc(id)+`</sca:JobId></sca:CancelJobRequest>`)
		}
	}()
	rs, b, err := wsdCall(ctx, s.URL, "RetrieveImage", `<sca:RetrieveImageRequest><sca:DocumentDescription><sca:DocumentName>IMAGE000.JPG</sca:DocumentName></sca:DocumentDescription><sca:JobId>`+esc(id)+`</sca:JobId><sca:JobToken>`+esc(tok)+`</sca:JobToken></sca:RetrieveImageRequest>`)
	if err != nil {
		return nil, err
	}
	mt, p, err := mime.ParseMediaType(rs.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(mt, "multipart/") {
		return nil, errors.New("skener poslal neznámu odpoveď")
	}
	mr := multipart.NewReader(bytes.NewReader(b), p["boundary"])
	for i := 0; ; i++ {
		part, err := mr.NextRawPart()
		if err != nil {
			return nil, errors.New("skener neposlal obrázok")
		}
		d, err := io.ReadAll(part)
		if i > 0 && len(d) > 0 {
			if err != nil {
				return nil, errors.New("prenos skenu sa prerušil")
			}
			done = true
			return d, nil
		}
	}
}
