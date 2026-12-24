// Tlač a sken – lokálny ovládač pre Epson EcoTank (L3270 Series) cez Wi-Fi.
package main

import (
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web
var webFS embed.FS

const version = "v2"

type job struct {
	mu     sync.Mutex
	pages  [][]byte
	cancel context.CancelFunc
	State  string `json:"state"` // new, sending, done, error, canceled
	Error  string `json:"error"`
	sent   atomic.Int64
	total  int64
}

type server struct {
	mu    sync.Mutex
	jobs  map[string]*job
	eps   map[string]endpoint
	scans map[string]*scanner
	find  sync.Mutex
	cfg   string
}

// okIP pustí program len na zariadenia v domácej sieti.
func okIP(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback())
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, code int, err error) {
	msg := err.Error()
	var ne net.Error
	if errors.Is(err, context.Canceled) {
		msg = "Zrušené."
	} else if errors.As(err, &ne) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		msg = "Tlačiareň neodpovedá. Je zapnutá a na rovnakej Wi-Fi?"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

type found struct {
	IP     string   `json:"ip"`
	Name   string   `json:"name"`
	UUID   string   `json:"uuid"`
	State  int      `json:"state"`
	Reason []string `json:"reasons"`
	Inks   []ink    `json:"inks"`
	Queued int      `json:"queued"`
	Format []string `json:"formats"`
}
type ink struct {
	Name  string `json:"name"`
	Color string `json:"color"`
	Level int    `json:"level"`
}

func describe(ip string, a ippAttrs) found {
	f := found{IP: ip, UUID: a.str("printer-uuid"), Name: a.str("printer-make-and-model"), Reason: a.strs("printer-state-reasons"), Inks: []ink{}, Format: a.strs("document-format-supported")}
	if f.Name == "" {
		f.Name = a.str("printer-info")
	}
	if s := a.ints("printer-state"); len(s) > 0 {
		f.State = s[0]
	}
	if s := a.ints("queued-job-count"); len(s) > 0 {
		f.Queued = s[0]
	}
	n, c, l := a.strs("marker-names"), a.strs("marker-colors"), a.ints("marker-levels")
	for i := range l {
		k := ink{Level: l[i]}
		if i < len(n) {
			k.Name = n[i]
		}
		if i < len(c) {
			k.Color = c[i]
		}
		f.Inks = append(f.Inks, k)
	}
	return f
}

func (s *server) ipp(ctx context.Context, ip string) (endpoint, ippAttrs, error) {
	s.mu.Lock()
	e, ok := s.eps[ip]
	s.mu.Unlock()
	if ok {
		c, cancel := context.WithTimeout(ctx, 6*time.Second)
		a, err := e.attributes(c)
		cancel()
		if err == nil {
			return e, a, nil
		}
		var ne *net.OpError
		if errors.As(err, &ne) && ne.Op == "dial" {
			return e, nil, err
		}
	}
	e, a, err := findIPP(ctx, ip, *ippPort)
	if err == nil {
		s.mu.Lock()
		s.eps[ip] = e
		s.mu.Unlock()
	}
	return e, a, err
}

func (s *server) discover(ctx context.Context) []found {
	var ips []string
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil || !n.IP.IsPrivate() {
				continue
			}
			v := n.IP.To4()
			for h := 1; h < 255; h++ {
				ip := net.IPv4(v[0], v[1], v[2], byte(h)).String()
				if byte(h) != v[3] && !slices.Contains(ips, ip) {
					ips = append(ips, ip)
				}
			}
		}
	}
	out := []found{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 100)
	for _, ip := range ips {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			d := net.Dialer{Timeout: 1500 * time.Millisecond}
			c, err := d.DialContext(ctx, "tcp4", net.JoinHostPort(ip, *ippPort))
			<-sem
			if err != nil {
				return
			}
			c.Close()
			if _, a, err := s.ipp(ctx, ip); err == nil {
				mu.Lock()
				out = append(out, describe(ip, a))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	epson := func(f found) int {
		if strings.Contains(strings.ToLower(f.Name), "epson") {
			return 0
		}
		return 1
	}
	slices.SortFunc(out, func(a, b found) int {
		if d := epson(a) - epson(b); d != 0 {
			return d
		}
		return strings.Compare(a.IP, b.IP)
	})
	return out
}

func buildJob(p paper, media, q byte, mono, uni bool, pages [][]byte, copies int) [][]byte {
	out := [][]byte{escprHeader(p, media, q, mono, uni)}
	total := len(pages) * copies
	for i := 0; i < total; i++ {
		out = append(out, escprPageStart(i < total-1), pages[i%len(pages)], escprPageEnd())
	}
	return append(out, escprFooter())
}

type parts struct {
	list [][]byte
	j    *job
}

func (p *parts) Read(b []byte) (int, error) {
	for len(p.list) > 0 && len(p.list[0]) == 0 {
		p.list = p.list[1:]
	}
	if len(p.list) == 0 {
		return 0, io.EOF
	}
	n := copy(b, p.list[0])
	p.list[0] = p.list[0][n:]
	p.j.sent.Add(int64(n))
	return n, nil
}

func (s *server) send(ctx context.Context, j *job, ip, title string, data [][]byte) error {
	e, a, err := s.ipp(ctx, ip)
	if err == nil {
		f := a.strs("document-format-supported")
		format := "application/octet-stream"
		for _, x := range f {
			if strings.Contains(strings.ToLower(x), "epson.escpr") && !strings.Contains(strings.ToLower(x), "escpr2") {
				format = x
			}
		}
		if slices.Contains(f, format) || len(f) == 0 {
			r := newIPP(0x0002, e.ippURI())
			r.attr(0x42, "requesting-user-name", "epson-tlac")
			r.attr(0x42, "job-name", title)
			r.attr(0x49, "document-format", format)
			for try := 0; ; try++ {
				j.sent.Store(0)
				_, err := e.do(ctx, r.Bytes(), &parts{slices.Clone(data), j}, j.total)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				var ie ippError
				if err == nil || !errors.As(err, &ie) || ie != 0x0507 || try >= 20 {
					return err
				}
				select { // tlačiareň ešte robí predošlú úlohu
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(3 * time.Second):
				}
			}
		}
	}
	// záloha: priama tlač na port 9100
	c, derr := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp4", net.JoinHostPort(ip, "9100"))
	if derr != nil {
		if err != nil {
			return err
		}
		return derr
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	_, err = io.Copy(c, &parts{slices.Clone(data), j})
	if err == nil {
		err = c.Close()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (s *server) routes(m *http.ServeMux) {
	m.HandleFunc("GET /api/hello", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"app": "epson-tlac", "version": version, "saved": s.saved(), "local": isLoopback(r), "phone": phoneURLs(r)})
	})
	m.HandleFunc("GET /api/discover", func(w http.ResponseWriter, r *http.Request) { reply(w, s.discover(r.Context())) })
	m.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		ip := r.FormValue("ip")
		_, a, err := s.ipp(r.Context(), ip)
		if err != nil {
			fail(w, 502, err)
			return
		}
		f := describe(ip, a)
		if r.FormValue("save") != "" {
			s.save(f)
		}
		reply(w, f)
	})
	m.HandleFunc("GET /api/connect", func(w http.ResponseWriter, r *http.Request) { reply(w, s.connect(r.Context())) })
	m.HandleFunc("POST /api/job", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(uuid(), "urn:uuid:")
		s.mu.Lock()
		for k, j := range s.jobs { // v pamäti držíme len bežiace úlohy
			j.mu.Lock()
			if j.State != "sending" {
				delete(s.jobs, k)
			}
			j.mu.Unlock()
		}
		s.jobs[id] = &job{State: "new"}
		s.mu.Unlock()
		reply(w, map[string]string{"id": id})
	})
	get := func(w http.ResponseWriter, r *http.Request) *job {
		s.mu.Lock()
		defer s.mu.Unlock()
		j := s.jobs[r.PathValue("id")]
		if j == nil {
			fail(w, 404, errors.New("úloha neexistuje"))
		}
		return j
	}
	m.HandleFunc("POST /api/job/{id}/page", func(w http.ResponseWriter, r *http.Request) {
		j := get(w, r)
		if j == nil {
			return
		}
		p, ok := papers[r.FormValue("paper")]
		if !ok {
			fail(w, 400, errors.New("neznámy papier"))
			return
		}
		buf := make([]byte, p.AW*p.AH*4)
		var body io.Reader = http.MaxBytesReader(w, r.Body, int64(len(buf)+1<<20))
		if r.Header.Get("Content-Encoding") == "gzip" {
			z, err := gzip.NewReader(body)
			if err != nil {
				fail(w, 400, errors.New("neúplné dáta strany"))
				return
			}
			body = z
		}
		if _, err := io.ReadFull(body, buf); err != nil {
			fail(w, 400, errors.New("neúplné dáta strany"))
			return
		}
		pg := escprPage(buf, p.AW, p.AH, r.FormValue("mono") == "1")
		j.mu.Lock()
		j.pages = append(j.pages, pg)
		j.mu.Unlock()
		reply(w, map[string]int{"bytes": len(pg)})
	})
	m.HandleFunc("POST /api/job/{id}/send", func(w http.ResponseWriter, r *http.Request) {
		j := get(w, r)
		if j == nil {
			return
		}
		p, ok := papers[r.FormValue("paper")]
		md, ok2 := medias[r.FormValue("media")]
		q, _ := strconv.Atoi(r.FormValue("quality"))
		n, _ := strconv.Atoi(r.FormValue("copies"))
		j.mu.Lock()
		defer j.mu.Unlock()
		if !ok || !ok2 || q < 0 || q > 2 || n < 1 || n > 99 || len(j.pages) == 0 || j.State != "new" {
			fail(w, 400, errors.New("neplatné nastavenie tlače"))
			return
		}
		data := buildJob(p, md, byte(q), r.FormValue("mono") == "1", r.FormValue("uni") == "1", j.pages, n)
		for _, b := range data {
			j.total += int64(len(b))
		}
		ctx, cancel := context.WithCancel(context.Background())
		j.State, j.cancel = "sending", cancel
		ip, title := r.FormValue("ip"), r.FormValue("title")
		if t := []rune(title); len(t) > 60 {
			title = string(t[:60])
		}
		go func() {
			err := s.send(ctx, j, ip, title, data)
			cancel()
			j.mu.Lock()
			defer j.mu.Unlock()
			j.pages = nil
			switch {
			case errors.Is(err, context.Canceled):
				j.State = "canceled"
			case err != nil:
				j.State, j.Error = "error", err.Error()
			default:
				j.State = "done"
			}
		}()
		reply(w, map[string]bool{"ok": true})
	})
	m.HandleFunc("GET /api/job/{id}", func(w http.ResponseWriter, r *http.Request) {
		if j := get(w, r); j != nil {
			j.mu.Lock()
			defer j.mu.Unlock()
			reply(w, map[string]any{"state": j.State, "error": j.Error, "sent": j.sent.Load(), "total": j.total})
		}
	})
	m.HandleFunc("POST /api/job/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		if j := get(w, r); j != nil {
			j.mu.Lock()
			defer j.mu.Unlock()
			if j.cancel != nil {
				j.cancel()
			}
			reply(w, map[string]bool{"ok": true})
		}
	})
	m.HandleFunc("POST /api/maint", func(w http.ResponseWriter, r *http.Request) {
		c, ok := maintenance[r.FormValue("cmd")]
		if !ok {
			fail(w, 400, errors.New("neznámy príkaz"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		if err := s.send(ctx, &job{total: int64(len(c))}, r.FormValue("ip"), "Údržba", [][]byte{[]byte(c)}); err != nil {
			fail(w, 502, err)
			return
		}
		reply(w, map[string]bool{"ok": true})
	})
	scan := func(ctx context.Context, ip string) (*scanner, error) {
		s.mu.Lock()
		c := s.scans[ip]
		s.mu.Unlock()
		if c != nil {
			return c, nil
		}
		c, err := findScanner(ctx, ip, *wsdAddr)
		if err == nil {
			s.mu.Lock()
			s.scans[ip] = c
			s.mu.Unlock()
		}
		return c, err
	}
	m.HandleFunc("GET /api/scanner", func(w http.ResponseWriter, r *http.Request) {
		c, err := scan(r.Context(), r.FormValue("ip"))
		if err != nil {
			fail(w, 502, err)
			return
		}
		reply(w, c)
	})
	m.HandleFunc("POST /api/scan", func(w http.ResponseWriter, r *http.Request) {
		ip := r.FormValue("ip")
		c, err := scan(r.Context(), ip)
		if err != nil {
			fail(w, 502, err)
			return
		}
		dpi, _ := strconv.Atoi(r.FormValue("dpi"))
		wd, _ := strconv.Atoi(r.FormValue("w"))
		ht, _ := strconv.Atoi(r.FormValue("h"))
		if !slices.Contains(c.Res, dpi) || wd < 100 || ht < 100 {
			fail(w, 400, errors.New("neplatné nastavenie skenu"))
			return
		}
		wd, ht = min(wd, c.MaxW), min(ht, c.MaxH)
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Minute)
		defer cancel()
		f := map[string]func(context.Context, *scanner, int, int, int, bool) ([]byte, error){"wsd": wsdScan, "escl": esclScan, "esci2": esciScan}[c.Proto]
		b, err := f(ctx, c, dpi, wd, ht, r.FormValue("gray") == "1")
		if err != nil {
			s.mu.Lock()
			delete(s.scans, ip) // nabudúce skener vyhľadáme odznova
			s.mu.Unlock()
			fail(w, 502, err)
			return
		}
		w.Header().Set("Content-Type", http.DetectContentType(b))
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.Write(b)
	})
	m.HandleFunc("POST /api/quit", func(w http.ResponseWriter, r *http.Request) {
		if !isLoopback(r) {
			fail(w, 403, errors.New("Vypnúť sa dá len na počítači, kde aplikácia beží."))
			return
		}
		reply(w, map[string]bool{"ok": true})
		go func() { time.Sleep(300 * time.Millisecond); os.Exit(0) }()
	})
	sub, _ := fs.Sub(webFS, "web")
	files := http.FileServerFS(sub)
	types := map[string]string{".mjs": "text/javascript", ".js": "text/javascript", ".css": "text/css; charset=utf-8", ".html": "text/html; charset=utf-8"}
	m.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		// typy nastavujeme sami – Windows ich v registroch máva pokazené
		if t := types[path.Ext(r.URL.Path)]; t != "" {
			w.Header().Set("Content-Type", t)
		}
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
}

// guard: stránka na internete nesmie cez prehliadač ovládať tlačiareň.
func guard(port string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !okHost(r.Host, port) || !okIP(clientIP(r)) {
			http.Error(w, "forbidden", 403)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Header.Get("X-Epson-Tlac") != "1" {
				http.Error(w, "forbidden", 403)
				return
			}
			if q := r.URL.Query(); q.Has("ip") && !okIP(q.Get("ip")) {
				fail(w, 400, errors.New("Zadaj IP adresu z domácej siete, napr. 192.168.1.50."))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func openBrowser(u string) {
	switch runtime.GOOS {
	case "windows":
		exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	case "darwin":
		exec.Command("open", u).Start()
	default:
		exec.Command("xdg-open", u).Start()
	}
}

var (
	port      = flag.Int("port", 8632, "port aplikácie")
	onlyLocal = flag.Bool("local", false, "len pre tento počítač, bez prístupu z telefónov")
	noBrowser = flag.Bool("no-browser", false, "neotvárať prehliadač")
	ippPort   = flag.String("ipp-port", "631", "IPP port tlačiarne")
	wsdAddr   = flag.String("wsd", "", "adresa WSD zariadenia (na riešenie problémov)")
)

func main() {
	flag.Parse()
	if *wsdAddr != "" {
		if u, err := url.Parse(*wsdAddr); err != nil || !okIP(u.Hostname()) {
			fmt.Println("Neplatná WSD adresa.")
			os.Exit(1)
		}
	}
	var ln net.Listener
	var err error
	p := *port
	for ; p < *port+10; p++ {
		ln, err = listen(p)
		if err == nil {
			break
		}
		// už beží? stačí otvoriť okno
		rq, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/api/hello", p), nil)
		rq.Header.Set("X-Epson-Tlac", "1")
		c := http.Client{Timeout: time.Second}
		if rs, e := c.Do(rq); e == nil {
			b, _ := io.ReadAll(io.LimitReader(rs.Body, 1000))
			rs.Body.Close()
			if strings.Contains(string(b), "epson-tlac") {
				openBrowser(fmt.Sprintf("http://127.0.0.1:%d/", p))
				return
			}
		}
	}
	if err != nil {
		fmt.Println("Program sa nepodarilo spustiť:", err)
		time.Sleep(10 * time.Second)
		os.Exit(1)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = os.TempDir()
	}
	s := &server{jobs: map[string]*job{}, eps: map[string]endpoint{}, scans: map[string]*scanner{}, cfg: filepath.Join(dir, "epson-tlac", "tlaciaren.json")}
	m := http.NewServeMux()
	s.routes(m)
	u := fmt.Sprintf("http://127.0.0.1:%d/", p)
	phone := ""
	if a := lanIPs(); !*onlyLocal && len(a) > 0 {
		phone = fmt.Sprintf("  Z telefónu na tej istej Wi-Fi: http://%s:%d/\n", a[0].IP, p)
	}
	fmt.Printf("\n  Epson – tlač a sken %s\n\n  Aplikácia beží na adrese:  %s\n%s  Toto okno nechaj otvorené. Keď ho zavrieš, aplikácia sa vypne.\n\n", version, u, phone)
	if !*noBrowser {
		go func() { time.Sleep(300 * time.Millisecond); openBrowser(u) }()
	}
	fmt.Println(http.Serve(ln, guard(strconv.Itoa(p), m)))
}
