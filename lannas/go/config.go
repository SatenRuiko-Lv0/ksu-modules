package main

import (
	"bufio"
	"crypto/subtle"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type ShareMount struct {
	Name string
	Path string
}

type Config struct {
	Username string
	Password string
	ReadOnly bool
	LANOnly  bool

	FTPEnabled bool
	FTPPort    int
	FTPPasvMin int
	FTPPasvMax int

	WebDAVEnabled bool
	HTTPPort      int

	DLNAEnabled bool
	DLNAName    string
	DLNAShare   string

	MDNSEnabled  bool
	MDNSHostname string

	Shares []ShareMount
}

func DefaultConfig() Config {
	return Config{
		Username:      "admin",
		Password:      "123456",
		ReadOnly:      false,
		LANOnly:       true,
		FTPEnabled:    true,
		FTPPort:       1111,
		FTPPasvMin:    50000,
		FTPPasvMax:    50099,
		WebDAVEnabled: true,
		HTTPPort:      1112,
		DLNAEnabled:   true,
		DLNAName:      "OnePlus 8T 家庭影院",
		DLNAShare:     "内网云盘",
		MDNSEnabled:   true,
		MDNSHostname:  "lannas",
		Shares: []ShareMount{
			{Name: "内网云盘", Path: "/storage/emulated/0/内网云盘"},
			{Name: "sdcard", Path: "/storage/emulated/0"},
			{Name: "box", Path: "/data/adb/coreproxy"},
		},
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
			if val[i] == '\\' && q == '"' && i+1 < len(val) {
				i++
				continue
			}
			if val[i] == q {
				out := val[1:i]
				if q == '"' {
					out = strings.ReplaceAll(out, `\"`, `"`)
					out = strings.ReplaceAll(out, `\\`, `\`)
				}
				return out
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

func parseBool(v string) bool {
	return strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
}

func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	f, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer f.Close()

	var parsedShares []ShareMount
	inShares := false
	var curShare *ShareMount

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		raw := sc.Text()
		trim := strings.TrimSpace(raw)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}

		// Handle shares list entries (indented or leading '-')
		if inShares {
			if strings.HasPrefix(trim, "-") {
				if curShare != nil && curShare.Name != "" && curShare.Path != "" {
					parsedShares = append(parsedShares, *curShare)
				}
				curShare = &ShareMount{}
				rest := strings.TrimSpace(strings.TrimPrefix(trim, "-"))
				if c := strings.IndexByte(rest, ':'); c > 0 {
					k := strings.TrimSpace(rest[:c])
					v := stripComment(rest[c+1:])
					if k == "name" {
						curShare.Name = v
					} else if k == "path" {
						curShare.Path = v
					}
				}
				continue
			}
			if strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t") {
				if curShare != nil {
					if c := strings.IndexByte(trim, ':'); c > 0 {
						k := strings.TrimSpace(trim[:c])
						v := stripComment(trim[c+1:])
						if k == "name" {
							curShare.Name = v
						} else if k == "path" {
							curShare.Path = v
						}
					}
				}
				continue
			}
			// Exited shares block
			if curShare != nil && curShare.Name != "" && curShare.Path != "" {
				parsedShares = append(parsedShares, *curShare)
			}
			curShare = nil
			inShares = false
		}

		colon := strings.IndexByte(trim, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(trim[:colon])
		val := stripComment(trim[colon+1:])

		switch key {
		case "shares":
			inShares = true
		case "username":
			cfg.Username = val
		case "password":
			cfg.Password = val
		case "read_only":
			cfg.ReadOnly = parseBool(val)
		case "lan_only":
			cfg.LANOnly = parseBool(val)
		case "ftp_enabled":
			cfg.FTPEnabled = parseBool(val)
		case "ftp_port":
			if v, err := strconv.Atoi(val); err == nil && v >= 1 && v <= 65535 {
				cfg.FTPPort = v
			}
		case "ftp_pasv_min":
			if v, err := strconv.Atoi(val); err == nil && v >= 1024 && v <= 65535 {
				cfg.FTPPasvMin = v
			}
		case "ftp_pasv_max":
			if v, err := strconv.Atoi(val); err == nil && v >= 1024 && v <= 65535 {
				cfg.FTPPasvMax = v
			}
		case "webdav_enabled":
			cfg.WebDAVEnabled = parseBool(val)
		case "http_port":
			if v, err := strconv.Atoi(val); err == nil && v >= 1 && v <= 65535 {
				cfg.HTTPPort = v
			}
		case "dlna_enabled":
			cfg.DLNAEnabled = parseBool(val)
		case "dlna_name":
			if val != "" {
				cfg.DLNAName = val
			}
		case "dlna_share":
			if val != "" {
				cfg.DLNAShare = val
			}
		case "mdns_enabled":
			cfg.MDNSEnabled = parseBool(val)
		case "mdns_hostname":
			if val != "" {
				cfg.MDNSHostname = strings.TrimSuffix(strings.ToLower(val), ".local")
			}
		}
	}
	if curShare != nil && curShare.Name != "" && curShare.Path != "" {
		parsedShares = append(parsedShares, *curShare)
	}
	if err := sc.Err(); err != nil {
		return cfg, err
	}
	if len(parsedShares) > 0 {
		var clean []ShareMount
		for _, s := range parsedShares {
			name := strings.Trim(strings.ReplaceAll(s.Name, "/", "_"), " ")
			if name == "" || s.Path == "" {
				continue
			}
			clean = append(clean, ShareMount{Name: name, Path: filepath.Clean(s.Path)})
		}
		if len(clean) > 0 {
			cfg.Shares = clean
		}
	}
	if cfg.FTPPasvMax < cfg.FTPPasvMin {
		cfg.FTPPasvMin, cfg.FTPPasvMax = 50000, 50099
	}
	return cfg, nil
}

func (c Config) CheckAuth(user, pass string) bool {
	if c.Username == "" && c.Password == "" {
		return true
	}
	uOK := subtle.ConstantTimeCompare([]byte(user), []byte(c.Username)) == 1
	pOK := subtle.ConstantTimeCompare([]byte(pass), []byte(c.Password)) == 1
	return uOK && pOK
}

// IsLANAddr enforces strict LAN-only access so LanNAS is NEVER reachable from carrier public WAN IPv4/IPv6.
func IsLANAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	host = strings.Trim(host, "[]")
	if zone := strings.IndexByte(host, '%'); zone >= 0 {
		host = host[:zone]
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// Also permit RFC 6598 CGNAT local bridges 100.64.0.0/10 only if explicitly needed? No: carrier CGNAT uses 100.64/10; keep strict RFC1918 + loopback!
		return ip4[0] == 10 ||
			(ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31) ||
			(ip4[0] == 192 && ip4[1] == 168) ||
			ip4[0] == 127
	}
	return false
}
