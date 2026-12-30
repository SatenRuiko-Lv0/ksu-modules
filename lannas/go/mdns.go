package main

import (
	"context"
	"encoding/binary"
	"net"
	"strings"
	"time"
)

// RunMDNSResponder runs a minimal zero-dependency RFC 6762 mDNS A-record responder
// so LAN devices can open http://8t.local:1112 or ftp://8t.local:1111 without memorizing IPs.
func RunMDNSResponder(ctx context.Context, app *App) {
	cfg := app.GetConfig()
	if !cfg.MDNSEnabled || cfg.MDNSHostname == "" {
		return
	}
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	bound := make(map[string]*net.UDPConn)

	syncListeners := func() {
		active := make(map[string]bool)
		for _, li := range listLANIPv4Interfaces() {
			key := li.iface.Name + ":" + li.ip.String()
			active[key] = true
			if _, ok := bound[key]; ok {
				continue
			}
			ifc := li.iface
			if c, err := net.ListenMulticastUDP("udp4", &ifc, group); err == nil {
				bound[key] = c
				go serveMDNSConn(ctx, app, c, li.ip, group)
			}
		}
		for k, c := range bound {
			if !active[k] && k != "wildcard" {
				_ = c.Close()
				delete(bound, k)
			}
		}
		if len(bound) == 0 {
			if c, err := net.ListenMulticastUDP("udp4", nil, group); err == nil {
				bound["wildcard"] = c
				go serveMDNSConn(ctx, app, c, nil, group)
			}
		}
	}

	syncListeners()
	if len(bound) > 0 {
		logf("INFO", "mDNS responder active for %s.local (%d interfaces)", cfg.MDNSHostname, len(bound))
	}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, c := range bound {
				_ = c.Close()
			}
			return
		case <-tick.C:
			syncListeners()
		}
	}
}

func serveMDNSConn(ctx context.Context, app *App, conn *net.UDPConn, fixedIP net.IP, group *net.UDPAddr) {
	buf := make([]byte, 1500)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		if n < 12 || !IsLANAddr(src.String()) {
			continue
		}
		flags := binary.BigEndian.Uint16(buf[2:4])
		if flags&0x8000 != 0 {
			continue // ignore responses
		}
		qdCount := int(binary.BigEndian.Uint16(buf[4:6]))
		if qdCount == 0 || qdCount > 16 {
			continue
		}
		want := strings.ToLower(app.GetConfig().MDNSHostname) + ".local"
		off := 12
		matched := false
		for q := 0; q < qdCount && off < n; q++ {
			name, nextOff, ok := parseDNSName(buf[:n], off)
			if !ok || nextOff+4 > n {
				break
			}
			qtype := binary.BigEndian.Uint16(buf[nextOff : nextOff+2])
			off = nextOff + 4
			if strings.EqualFold(strings.TrimSuffix(name, "."), want) && (qtype == 1 || qtype == 255) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		ip := fixedIP
		if ip == nil {
			lanIfs := listLANIPv4Interfaces()
			for _, li := range lanIfs {
				if src4 := src.IP.To4(); src4 != nil && li.ip[0] == src4[0] && li.ip[1] == src4[1] && li.ip[2] == src4[2] {
					ip = li.ip
					break
				}
			}
			if ip == nil && len(lanIfs) > 0 {
				ip = lanIfs[0].ip
			}
		}
		if ip == nil || ip.To4() == nil {
			continue
		}
		resp := buildMDNSAResponse(want, ip.To4())
		if uc, derr := net.DialUDP("udp4", &net.UDPAddr{IP: ip, Port: 0}, group); derr == nil {
			_, _ = uc.Write(resp)
			_ = uc.Close()
		}
	}
}

func parseDNSName(pkt []byte, off int) (string, int, bool) {
	var labels []string
	jumped := false
	endOff := off
	for steps := 0; steps < 64 && off < len(pkt); steps++ {
		l := int(pkt[off])
		if l == 0 {
			if !jumped {
				endOff = off + 1
			}
			return strings.Join(labels, "."), endOff, true
		}
		if l&0xc0 == 0xc0 {
			if off+1 >= len(pkt) {
				return "", off, false
			}
			if !jumped {
				endOff = off + 2
				jumped = true
			}
			off = int(binary.BigEndian.Uint16(pkt[off:off+2]) & 0x3fff)
			continue
		}
		off++
		if off+l > len(pkt) {
			return "", off, false
		}
		labels = append(labels, string(pkt[off:off+l]))
		off += l
	}
	return "", off, false
}

func buildMDNSAResponse(fqdn string, ip4 net.IP) []byte {
	var out []byte
	// Header: ID=0, Flags=0x8400 (Response + Authoritative), QD=0, AN=1, NS=0, AR=0
	out = append(out, 0, 0, 0x84, 0x00, 0, 0, 0, 1, 0, 0, 0, 0)
	for _, lbl := range strings.Split(strings.TrimSuffix(fqdn, "."), ".") {
		if len(lbl) > 63 {
			lbl = lbl[:63]
		}
		out = append(out, byte(len(lbl)))
		out = append(out, lbl...)
	}
	out = append(out, 0)
	// Type=A (1), Class=IN|CacheFlush (0x8001), TTL=120, RDLENGTH=4, IPv4
	out = append(out, 0, 1, 0x80, 0x01, 0, 0, 0, 120, 0, 4)
	out = append(out, ip4[0], ip4[1], ip4[2], ip4[3])
	return out
}
