package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Role              string // "server" (8T) or "client" (13T)
	Protocol          string // "both" (UDP SQ + UDP-triggered TCP Reality XHTTP), "udp", or "tcp"
	WANPort           int    // Local external WAN IPv6 port (e.g. 443, customizable)
	PeerHost          string // Peer DDNS domain (resolved via AliDNS DoH) OR literal IPv6
	PeerPort          int    // Remote peer WAN IPv6 port (e.g. 443, customizable)
	LocalListen       string // Client mode: local Mihomo connects here (UDP & TCP, e.g. 127.0.0.1:14430)
	LocalTarget       string // Server mode: forward punched UDP traffic here (e.g. 127.0.0.1:10822 ShadowQUIC)
	TCPLocalTarget    string // Server mode: forward punched TCP traffic here (e.g. 127.0.0.1:443 VLESS Reality XHTTP)
	RoutingMark       int    // SO_MARK to bypass CoreProxy TUN (default 0x10000000)
	ServerKnockSec    int    // Server UDP knock interval when idle (default 15s)
	ClientKeepalive   int    // Client UDP keepalive while active (default 20s)
	ClientIdleTimeout int    // Client stops keepalive after idle seconds -> 0 battery (default 180s)
	DNSRefreshSec     int    // Peer DDNS AAAA refresh interval (default 60s)
	DoHURL            string // DoH endpoint to bypass Mihomo FakeIP
}

func DefaultConfig() Config {
	return Config{
		Role:              "client",
		Protocol:          "both",
		WANPort:           443,
		PeerHost:          "peer.example.com",
		PeerPort:          443,
		LocalListen:       "127.0.0.1:14430",
		LocalTarget:       "127.0.0.1:10822",
		TCPLocalTarget:    "127.0.0.1:443",
		RoutingMark:       0x10000000,
		ServerKnockSec:    15,
		ClientKeepalive:   20,
		ClientIdleTimeout: 180,
		DNSRefreshSec:     60,
		DoHURL:            "https://dns.alidns.com/resolve",
	}
}

func stripComment(val string) string {
	val = strings.TrimSpace(val)
	if val == "" {
		return ""
	}
	if val[0] == '"' || val[0] == '\'' {
		q := val[0]
		for i := 1; i < len(val); i++ {
			if val[i] == q {
				return val[1:i]
			}
		}
		return strings.Trim(val, `"'`)
	}
	if idx := strings.Index(val, " #"); idx >= 0 {
		val = val[:idx]
	} else if idx := strings.Index(val, "\t#"); idx >= 0 {
		val = val[:idx]
	}
	return strings.TrimSpace(val)
}

func parseIntAuto(s string) (int, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(s), 0, 64)
	return int(v), err
}

func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	f, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer f.Close()

	tcpTargetSet := false
	localTargetSet := false

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		val := stripComment(line[colon+1:])

		switch key {
		case "role":
			if val == "server" || val == "client" {
				cfg.Role = val
			}
		case "protocol":
			v := strings.ToLower(val)
			if v == "udp" || v == "tcp" || v == "both" {
				cfg.Protocol = v
			}
		case "wan_port":
			if v, err := parseIntAuto(val); err == nil && v >= 1 && v <= 65535 {
				cfg.WANPort = v
			}
		case "peer_host":
			cfg.PeerHost = strings.Trim(val, "[]")
		case "peer_port":
			if v, err := parseIntAuto(val); err == nil && v >= 1 && v <= 65535 {
				cfg.PeerPort = v
			}
		case "local_listen":
			if val != "" {
				cfg.LocalListen = val
			}
		case "local_target":
			if val != "" {
				cfg.LocalTarget = val
				localTargetSet = true
			}
		case "tcp_local_target":
			if val != "" {
				cfg.TCPLocalTarget = val
				tcpTargetSet = true
			}
		case "routing_mark":
			if v, err := parseIntAuto(val); err == nil && v >= 0 {
				cfg.RoutingMark = v
			}
		case "server_knock_sec":
			if v, err := parseIntAuto(val); err == nil && v >= 3 && v <= 300 {
				cfg.ServerKnockSec = v
			}
		case "client_keepalive_sec":
			if v, err := parseIntAuto(val); err == nil && v >= 5 && v <= 120 {
				cfg.ClientKeepalive = v
			}
		case "client_idle_timeout_sec":
			if v, err := parseIntAuto(val); err == nil && v >= 15 && v <= 3600 {
				cfg.ClientIdleTimeout = v
			}
		case "dns_refresh_sec":
			if v, err := parseIntAuto(val); err == nil && v >= 10 && v <= 3600 {
				cfg.DNSRefreshSec = v
			}
		case "doh_url":
			if val != "" {
				cfg.DoHURL = val
			}
		}
	}
	if err := sc.Err(); err != nil {
		return cfg, err
	}
	if cfg.Protocol == "tcp" && localTargetSet && !tcpTargetSet {
		cfg.TCPLocalTarget = cfg.LocalTarget
	}
	if cfg.PeerHost == "" {
		return cfg, fmt.Errorf("peer_host is empty")
	}
	return cfg, nil
}
