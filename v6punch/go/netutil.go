package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func loadAndroidCertPool() *x509.CertPool {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	for _, dir := range []string{
		"/apex/com.android.conscrypt/cacerts",
		"/system/etc/security/cacerts",
		"/data/misc/user/0/cacerts-added",
	} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil && len(b) > 0 {
				pool.AppendCertsFromPEM(b)
			}
		}
	}
	return pool
}

// DetectLocalWANIPv6 finds the phone's active default WAN global IPv6 (works on Wi-Fi broadband & 5G mobile).
func DetectLocalWANIPv6(ctx context.Context) (iface string, ip6 string) {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	// 1. Resolve active default WAN interface via Android pref 31000 rule
	out, err := exec.CommandContext(cctx, "/system/bin/ip", "-6", "rule", "show").Output()
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "31000:") {
				f := strings.Fields(line)
				for i := 0; i < len(f)-1; i++ {
					if f[i] == "lookup" {
						iface = f[i+1]
						break
					}
				}
				break
			}
		}
	}
	if iface != "" {
		if _, err := strconv.Atoi(iface); err == nil {
			if raw, err := os.ReadFile("/data/misc/net/rt_tables"); err == nil {
				for _, line := range strings.Split(string(raw), "\n") {
					f := strings.Fields(line)
					if len(f) >= 2 && f[0] == iface {
						iface = f[1]
						break
					}
				}
			}
		}
	}

	// 2. Pick best non-deprecated global unicast IPv6 on that iface (prefer stable over temporary)
	pickFromIface := func(dev string) string {
		if dev == "" {
			return ""
		}
		aOut, err := exec.CommandContext(cctx, "/system/bin/ip", "-6", "-o", "addr", "show", "dev", dev, "scope", "global").Output()
		if err != nil {
			return ""
		}
		var fallback string
		for _, line := range strings.Split(string(aOut), "\n") {
			if strings.Contains(line, "deprecated") || strings.Contains(line, "tentative") {
				continue
			}
			f := strings.Fields(line)
			for i := 0; i < len(f)-1; i++ {
				if f[i] == "inet6" {
					addr := strings.SplitN(f[i+1], "/", 2)[0]
					ip := net.ParseIP(addr)
					if ip == nil || ip.To4() != nil || ip.IsLinkLocalUnicast() || ip.IsPrivate() || ip.IsLoopback() {
						continue
					}
					if !strings.Contains(line, "temporary") {
						return ip.String()
					}
					if fallback == "" {
						fallback = ip.String()
					}
				}
			}
		}
		return fallback
	}

	if ip := pickFromIface(iface); ip != "" {
		return iface, ip
	}

	if _, err := os.Stat("/data/adb/modules/ddnsgo/get_wan_ipv6.sh"); err == nil {
		if b, err := exec.CommandContext(cctx, "/system/bin/sh", "/data/adb/modules/ddnsgo/get_wan_ipv6.sh").Output(); err == nil {
			cand := strings.TrimSpace(string(b))
			if ip := net.ParseIP(cand); ip != nil && ip.To4() == nil {
				return iface, ip.String()
			}
		}
	}
	for _, dev := range []string{"wlan0", "rmnet_data2", "rmnet_data4", "rmnet_data1", "rmnet_data3", "ccmni0", "ccmni1"} {
		if ip := pickFromIface(dev); ip != "" {
			return dev, ip
		}
	}
	return iface, ""
}

type PeerResolver struct {
	mu         sync.RWMutex
	host       string
	dohURL     string
	cachedIP   net.IP
	lastLookup time.Time
	refreshing atomic.Bool
	client     *http.Client
}

func NewPeerResolver(host, dohURL string, routingMark int) *PeerResolver {
	baseDialer := &net.Dialer{
		Timeout:   2 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   makeSockControl(routingMark, false, false),
	}
	// CRITICAL: CoreProxy's fwmark 0x10000000 bypass rule (pref 6999) is in ip -6 rule, NOT ip -4 rule!
	// Always dial AliDNS IPv6 DoH endpoints FIRST so DoH 100% bypasses Mihomo TUN in ~20ms
	// and never stalls inside TUN!
	dialCtx := func(ctx context.Context, network, addr string) (net.Conn, error) {
		h, p, err := net.SplitHostPort(addr)
		if err == nil && strings.EqualFold(h, "dns.alidns.com") {
			candidates := []struct {
				netw string
				addr string
			}{
				{"tcp6", net.JoinHostPort("2400:3200::1", p)},
				{"tcp6", net.JoinHostPort("2400:3200:baba::1", p)},
				{"tcp4", net.JoinHostPort("223.5.5.5", p)},
				{"tcp4", net.JoinHostPort("223.6.6.6", p)},
			}
			var lastErr error
			for _, cand := range candidates {
				dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				c, cerr := baseDialer.DialContext(dctx, cand.netw, cand.addr)
				cancel()
				if cerr == nil {
					return c, nil
				}
				lastErr = cerr
			}
			return nil, lastErr
		}
		return baseDialer.DialContext(ctx, network, addr)
	}
	return &PeerResolver{
		host:   strings.Trim(host, "[] "),
		dohURL: dohURL,
		client: &http.Client{
			Timeout: 4 * time.Second,
			Transport: &http.Transport{
				DialContext:       dialCtx,
				DisableKeepAlives: true,
				TLSClientConfig: &tls.Config{
					RootCAs:    loadAndroidCertPool(),
					MinVersion: tls.VersionTLS12,
				},
			},
		},
	}
}

func (r *PeerResolver) UpdateHost(host, dohURL string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	host = strings.Trim(host, "[] ")
	if host != r.host || dohURL != r.dohURL {
		r.host = host
		r.dohURL = dohURL
		r.cachedIP = nil
		r.lastLookup = time.Time{}
	}
}

// Resolve returns the peer's IPv6. When a cached IP already exists and maxAge > 0,
// it returns immediately in 0ms (stale-while-revalidate) and refreshes asynchronously
// so DNS never blocks UDP or TCP data paths.
func (r *PeerResolver) Resolve(ctx context.Context, maxAge time.Duration) (net.IP, error) {
	r.mu.RLock()
	host := r.host
	dohURL := r.dohURL
	cached := r.cachedIP
	age := time.Since(r.lastLookup)
	r.mu.RUnlock()

	if ip := net.ParseIP(host); ip != nil {
		if ip.To4() != nil {
			return nil, fmt.Errorf("peer_host %q is IPv4, expected IPv6 or domain", host)
		}
		return ip, nil
	}
	if cached != nil && maxAge > 0 {
		if age >= maxAge && r.refreshing.CompareAndSwap(false, true) {
			go func() {
				defer r.refreshing.Store(false)
				bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, _ = r.refreshSync(bgCtx, host, dohURL)
			}()
		}
		return cached, nil
	}

	return r.refreshSync(ctx, host, dohURL)
}

func (r *PeerResolver) refreshSync(ctx context.Context, host, dohURL string) (net.IP, error) {
	ip, err := r.queryDoHAAAA(ctx, host, dohURL)
	if err != nil {
		r.mu.RLock()
		cached := r.cachedIP
		r.mu.RUnlock()
		if cached != nil {
			return cached, nil
		}
		return nil, err
	}

	r.mu.Lock()
	changed := r.cachedIP == nil || !r.cachedIP.Equal(ip)
	r.cachedIP = ip
	r.lastLookup = time.Now()
	r.mu.Unlock()

	if changed {
		logf("INFO", "resolved peer %s -> %s", host, ip.String())
	}
	return ip, nil
}

type dohResp struct {
	Status int `json:"Status"`
	Answer []struct {
		Type int    `json:"type"`
		Data string `json:"data"`
	} `json:"Answer"`
}

func (r *PeerResolver) queryDoHAAAA(ctx context.Context, host, dohURL string) (net.IP, error) {
	if dohURL == "" {
		dohURL = "https://dns.alidns.com/resolve"
	}
	u := fmt.Sprintf("%s?name=%s&type=28", dohURL, url.QueryEscape(host))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/dns-json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}
	var dr dohResp
	if err := json.Unmarshal(body, &dr); err != nil {
		return nil, err
	}
	for _, ans := range dr.Answer {
		if ans.Type == 28 {
			if ip := net.ParseIP(strings.TrimSpace(ans.Data)); ip != nil && ip.To4() == nil {
				return ip, nil
			}
		}
	}
	return nil, fmt.Errorf("no AAAA record for %s via DoH", host)
}
