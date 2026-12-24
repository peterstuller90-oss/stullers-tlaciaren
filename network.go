package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type savedPrinter struct {
	IP   string `json:"ip"`
	Name string `json:"name"`
	UUID string `json:"uuid"`
}

func (s *server) saved() *savedPrinter {
	b, err := os.ReadFile(s.cfg)
	var p savedPrinter
	if err != nil || json.Unmarshal(b, &p) != nil || !okIP(p.IP) {
		return nil
	}
	return &p
}

func (s *server) save(f found) {
	os.MkdirAll(filepath.Dir(s.cfg), 0o755)
	b, _ := json.Marshal(savedPrinter{f.IP, f.Name, f.UUID})
	os.WriteFile(s.cfg, b, 0o644)
}

type netIf struct {
	Name string `json:"name"`
	IP   string `json:"ip"`
	VPN  bool   `json:"vpn"`
}

var reVPN = regexp.MustCompile(`(?i)^(utun|tun|tap|ppp|wg|ipsec)\d*|vpn|wireguard|tailscale|zerotier`)
var reVirtual = regexp.MustCompile(`(?i)vethernet|virtualbox|vmware|docker|^br-|^veth|^bridge|wsl|hyper-v`)

// lanIPs vráti adresy tohto počítača, domácu sieť ako prvú.
func lanIPs() (out []netIf) {
	ifs, _ := net.Interfaces()
	main := ""
	// adresa, cez ktorú ide bežná prevádzka (nič sa pritom neposiela)
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		main = c.LocalAddr().(*net.UDPAddr).IP.String()
		c.Close()
	}
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || reVirtual.MatchString(i.Name) {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil || !n.IP.IsPrivate() {
				continue
			}
			x := netIf{i.Name, n.IP.String(), reVPN.MatchString(i.Name) || i.Flags&net.FlagPointToPoint != 0}
			if x.IP == main && !x.VPN {
				out = append([]netIf{x}, out...)
			} else {
				out = append(out, x)
			}
		}
	}
	return
}

// ssid zistí názov Wi-Fi, ak ho systém prezradí.
func ssid() string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var c *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		c = exec.CommandContext(ctx, "netsh", "wlan", "show", "interfaces")
	case "darwin":
		c = exec.CommandContext(ctx, "ipconfig", "getsummary", "en0")
	default:
		return ""
	}
	b, _ := c.Output()
	if m := regexp.MustCompile(`(?m)^\s*SSID\s*:\s*(.+?)\s*$`).FindSubmatch(b); m != nil && !strings.Contains(string(m[1]), "redacted") {
		return strings.ToValidUTF8(string(m[1]), "")
	}
	return ""
}

type connection struct {
	Printer    *found        `json:"printer"`
	Moved      bool          `json:"moved"` // našli sme ju na novej adrese
	Candidates []found       `json:"candidates"`
	Saved      *savedPrinter `json:"saved"`
	Net        []netIf       `json:"net"`
	SSID       string        `json:"ssid"`
	VPN        bool          `json:"vpn"`
}

// connect: skús uloženú adresu, inak prehľadaj sieť a tlačiareň spoznaj
// podľa jej trvalého UUID – zmena IP adresy tak nevadí.
func (s *server) connect(ctx context.Context) connection {
	s.find.Lock()
	defer s.find.Unlock()
	c := connection{Candidates: []found{}, Saved: s.saved(), Net: lanIPs()}
	if c.Net == nil {
		c.Net = []netIf{}
	}
	for _, n := range c.Net {
		c.VPN = c.VPN || n.VPN
	}
	same := func(f found) bool {
		if c.Saved.UUID != "" && f.UUID != "" {
			return c.Saved.UUID == f.UUID
		}
		return c.Saved.Name == f.Name
	}
	if c.Saved != nil {
		if _, a, err := s.ipp(ctx, c.Saved.IP); err == nil {
			if f := describe(c.Saved.IP, a); same(f) {
				c.Printer = &f
				return c
			}
		}
	}
	all := s.discover(ctx)
	for i := range all {
		if c.Saved != nil && same(all[i]) {
			c.Printer, c.Moved = &all[i], c.Saved.IP != all[i].IP
		}
	}
	if c.Printer == nil {
		// jediná tlačiareň rovnakého mena (alebo pri prvom spustení jediný Epson)
		var ep []*found
		for i := range all {
			if (c.Saved == nil && strings.Contains(strings.ToLower(all[i].Name), "epson")) || (c.Saved != nil && all[i].Name == c.Saved.Name) {
				ep = append(ep, &all[i])
			}
		}
		if len(ep) == 1 {
			c.Printer, c.Moved = ep[0], c.Saved != nil
		}
	}
	if c.Printer != nil {
		s.save(*c.Printer)
	} else {
		c.SSID = ssid()
		c.Candidates = all
	}
	return c
}

func clientIP(r *http.Request) string {
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	return h
}
func isLoopback(r *http.Request) bool {
	ip := net.ParseIP(clientIP(r))
	return ip != nil && ip.IsLoopback()
}

func okHost(host, port string) bool {
	h, p, err := net.SplitHostPort(host)
	return err == nil && p == port && (h == "localhost" || strings.HasSuffix(strings.ToLower(h), ".local") || okIP(h))
}

// phoneURLs sú adresy, na ktorých aplikáciu otvorí telefón.
func phoneURLs(r *http.Request) []string {
	out := []string{}
	if *onlyLocal {
		return out
	}
	_, p, _ := net.SplitHostPort(r.Host)
	if runtime.GOOS == "darwin" { // stály názov Macu, nezmení sa ani s IP adresou
		b, _ := exec.Command("scutil", "--get", "LocalHostName").Output()
		if n := strings.TrimSpace(string(b)); n != "" {
			out = append(out, "http://"+n+".local:"+p+"/")
		}
	}
	for _, n := range lanIPs() {
		if !n.VPN {
			out = append(out, "http://"+n.IP+":"+p+"/")
		}
	}
	return out
}

func listen(p int) (net.Listener, error) {
	// najprv over, že na porte nepočúva niekto iný len lokálne
	c, err := net.DialTimeout("tcp4", "127.0.0.1:"+strconv.Itoa(p), 300*time.Millisecond)
	if err == nil {
		c.Close()
		return nil, fmt.Errorf("port %d je obsadený: %w", p, errors.Join(syscall.EADDRINUSE))
	}
	h := "0.0.0.0"
	if *onlyLocal {
		h = "127.0.0.1"
	}
	return net.Listen("tcp4", h+":"+strconv.Itoa(p))
}
