package handover

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/trust"
)

// VisitScan reads Caddy's access log for a visitor from outside: a request
// to one of the lab's addresses (a name, not a bare IP address) from
// neither the home network, the lab's VPN, the lab's servers, nor this
// server (loopback or link-local), made after since. It's how the notice after a hand-over knows
// that visitors are reaching the new controller (the maintainer,
// 2026-12-01: until then, or for a day). Offset is how far it has read,
// so each scan reads only what Caddy has added since; a log that's
// shorter than that has been rolled over, and is read from the start.
type VisitScan struct {
	Log    string
	Since  time.Time
	Offset int64
}

// Seen reports whether the log has such a visit, reading on from Offset.
func (v *VisitScan) Seen() (bool, error) {
	f, err := os.Open(v.Log)
	if os.IsNotExist(err) {
		return false, nil // nothing public yet, so Caddy logs nothing
	} else if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if info.Size() < v.Offset {
		v.Offset = 0
	}
	if _, err := f.Seek(v.Offset, io.SeekStart); err != nil {
		return false, err
	}
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			// A line Caddy is still writing is read whole next time.
			if err == io.EOF {
				return false, nil
			}
			return false, err
		}
		v.Offset += int64(len(line))
		if outsideVisit(line, v.Since) {
			return true, nil
		}
	}
}

// accessEntry is the part of a line of Caddy's JSON access log this reads.
type accessEntry struct {
	TS      float64 `json:"ts"`
	Request struct {
		RemoteIP string `json:"remote_ip"`
		ClientIP string `json:"client_ip"`
		Host     string `json:"host"`
	} `json:"request"`
}

func outsideVisit(line []byte, since time.Time) bool {
	if !bytes.Contains(line, []byte(`"request"`)) {
		return false
	}
	var e accessEntry
	if json.Unmarshal(line, &e) != nil {
		return false
	}
	sec, frac := math.Modf(e.TS)
	if time.Unix(int64(sec), int64(frac*1e9)).Before(since) {
		return false
	}
	// Bots try the bare address; a visitor asks for one of the lab's.
	host := e.Request.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	// Through the lab's edge or Roostack Cloud's relay, PROXY protocol
	// gives Caddy the visitor's own address as client_ip.
	ip := e.Request.ClientIP
	if ip == "" {
		ip = e.Request.RemoteIP
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	// The server's own requests, monitoring's included, reach Caddy from
	// a link-local address through rootless Podman's network
	// (docs/ASSUMPTIONS.md P13): never a visitor from outside.
	return !addr.IsLoopback() && !addr.IsLinkLocalUnicast() && !trust.IsHome(addr) && !trust.ServersRange.Contains(addr) && !trust.DevicesRange.Contains(addr)
}
