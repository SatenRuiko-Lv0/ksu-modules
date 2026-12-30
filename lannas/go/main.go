package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultDataDir = "/data/adb/lannas"
	maxLogBytes    = 128 * 1024
)

var (
	logMu   sync.Mutex
	logPath string
)

func initLogger(path string) {
	logMu.Lock()
	defer logMu.Unlock()
	logPath = path
	_ = os.MkdirAll(filepath.Dir(path), 0700)
}

func logf(level, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	line := fmt.Sprintf("%s [%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), level, msg)
	logMu.Lock()
	defer logMu.Unlock()
	if logPath == "" {
		_, _ = os.Stderr.WriteString(line)
		return
	}
	if st, err := os.Stat(logPath); err == nil && st.Size() > maxLogBytes {
		if data, err := os.ReadFile(logPath); err == nil && len(data) > maxLogBytes/2 {
			tail := data[len(data)-maxLogBytes/2:]
			if nl := strings.IndexByte(string(tail), '\n'); nl >= 0 && nl+1 < len(tail) {
				tail = tail[nl+1:]
			}
			_ = os.WriteFile(logPath, tail, 0600)
		}
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err == nil {
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
}

type App struct {
	cfgPath string
	cfgMu   sync.RWMutex
	cfg     Config
	vfs     *VFS
}

func (a *App) GetConfig() Config {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.cfg
}

func (a *App) ReloadConfig() {
	cfg, err := LoadConfig(a.cfgPath)
	if err != nil {
		logf("WARN", "config reload failed: %v", err)
		return
	}
	a.cfgMu.Lock()
	a.cfg = cfg
	a.cfgMu.Unlock()
	a.vfs.Update(cfg.Shares)
	logf("INFO", "config reloaded (shares=%d lan_only=%v read_only=%v)", len(cfg.Shares), cfg.LANOnly, cfg.ReadOnly)
}

// --- Pure-Go SQLite B-tree leaf cell extractor for X-plore Settings.db credential migration ---
// Reads exact string lengths from SQLite record header varints without needing sqlite3 CLI.
func readSQLiteVarint(b []byte, i int) (uint64, int) {
	var v uint64
	for k := 0; k < 9 && i < len(b); k++ {
		c := b[i]
		i++
		if k == 8 {
			v = (v << 8) | uint64(c)
			return v, i
		}
		v = (v << 7) | uint64(c&0x7f)
		if c&0x80 == 0 {
			return v, i
		}
	}
	return v, i
}

func extractXplorePref(dbBytes []byte, key string) (string, bool) {
	needle := []byte(key)
	wantSerial := uint64(len(needle)*2 + 13)
	searchFrom := 0
	for searchFrom < len(dbBytes) {
		idx := bytes.Index(dbBytes[searchFrom:], needle)
		if idx < 0 {
			return "", false
		}
		pos := searchFrom + idx
		searchFrom = pos + 1
		// Look backwards up to 16 bytes for a valid SQLite record header: [hdrLen, st_id, st_name(=wantSerial), st_val]
		startMin := pos - 16
		if startMin < 0 {
			startMin = 0
		}
		for hStart := startMin; hStart < pos; hStart++ {
			hdrLen, p := readSQLiteVarint(dbBytes, hStart)
			if hdrLen < 4 || hdrLen > 24 || hStart+int(hdrLen) != pos {
				continue
			}
			// 3 columns: _id (NULL/int), name (TEXT == wantSerial), value (TEXT >= 13 odd)
			st0, p := readSQLiteVarint(dbBytes, p)
			st1, p := readSQLiteVarint(dbBytes, p)
			st2, p := readSQLiteVarint(dbBytes, p)
			if p != pos || st1 != wantSerial {
				continue
			}
			// Skip _id payload length if non-zero (ROWID alias is usually serial type 0 -> 0 bytes)
			idLen := 0
			switch st0 {
			case 0, 8, 9:
				idLen = 0
			case 1:
				idLen = 1
			case 2:
				idLen = 2
			case 3:
				idLen = 3
			case 4:
				idLen = 4
			default:
				continue
			}
			if idLen != 0 {
				continue
			}
			if st2 < 13 || st2%2 == 0 {
				continue
			}
			valLen := int((st2 - 13) / 2)
			vStart := pos + len(needle)
			if valLen >= 0 && valLen <= 128 && vStart+valLen <= len(dbBytes) {
				return string(dbBytes[vStart : vStart+valLen]), true
			}
		}
	}
	return "", false
}

func initConfigWithMigration(dstPath, xploreDB string) error {
	cfg := DefaultConfig()
	migrated := false
	if raw, err := os.ReadFile(xploreDB); err == nil {
		if u, ok := extractXplorePref(raw, "ftp_share_user"); ok && u != "" {
			cfg.Username = u
			migrated = true
		}
		if p, ok := extractXplorePref(raw, "ftp_share_pass"); ok && p != "" {
			cfg.Password = p
			migrated = true
		}
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0700); err != nil {
		return err
	}
	escQ := func(s string) string {
		s = strings.ReplaceAll(s, `\`, `\\`)
		s = strings.ReplaceAll(s, `"`, `\"`)
		return `"` + s + `"`
	}
	content := fmt.Sprintf(`# LanNAS v1.0 配置文件 (/data/adb/lannas/config.yaml)
# 修改保存后支持部分参数热重载；改端口请重启模块

# === 认证与安全 ===
username: %s
password: %s
read_only: false
lan_only: true            # 仅允许内网/热点/有线口访问，绝不暴露到公网

# === FTP 服务（多线程 + 断点续传 + UTF-8，无缝替代 X-plore）===
ftp_enabled: true
ftp_port: 1111
ftp_pasv_min: 50000
ftp_pasv_max: 50099

# === WebDAV (/dav/) + 网页云盘/播放器/文本编辑器/剪贴板/M3U ===
webdav_enabled: true
http_port: 1112

# === DLNA / UPnP 家庭影院（仅共享 dlna_share，绝不暴露 box/sdcard）===
dlna_enabled: true
dlna_name: "OnePlus 8T 家庭影院"
dlna_share: "内网云盘"

# === mDNS 局域网域名（浏览器/播放器可直接访问 8t.local:1112）===
mdns_enabled: true
mdns_hostname: "8t"

# === 虚拟根目录挂载点 ===
shares:
  - name: "内网云盘"
    path: "/storage/emulated/0/内网云盘"
  - name: "sdcard"
    path: "/storage/emulated/0"
  - name: "box"
    path: "/data/adb/coreproxy"
`, escQ(cfg.Username), escQ(cfg.Password))

	if err := os.WriteFile(dstPath, []byte(content), 0600); err != nil {
		return err
	}
	if migrated {
		fmt.Println("MIGRATED_XPLORE_CREDS=true")
	} else {
		fmt.Println("MIGRATED_XPLORE_CREDS=false")
	}
	return nil
}

func main() {
	_ = os.Chdir("/")
	_ = os.Setenv("TZ", "Asia/Shanghai")
	time.Local = time.FixedZone("CST", 8*3600)

	cfgPath := flag.String("config", filepath.Join(defaultDataDir, "config.yaml"), "path to config.yaml")
	logFile := flag.String("log", filepath.Join(defaultDataDir, "run.log"), "path to run.log")
	doInit := flag.Bool("init-config", false, "create initial config.yaml (migrating X-plore FTP creds if present) and exit")
	doCheck := flag.Bool("check", false, "validate config and exit")
	flag.Parse()

	if *doInit {
		if _, err := os.Stat(*cfgPath); err == nil {
			fmt.Println("CONFIG_EXISTS=true")
			return
		}
		if err := initConfigWithMigration(*cfgPath, "/data/data/com.lonelycatgames.Xplore/databases/Settings.db"); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
			os.Exit(1)
		}
		return
	}

	cfg, err := LoadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: failed to load %s: %v\n", *cfgPath, err)
		os.Exit(1)
	}
	if *doCheck {
		var names []string
		for _, s := range cfg.Shares {
			names = append(names, s.Name+"="+s.Path)
		}
		fmt.Printf("ftp=:%d(%v) http_webdav=:%d(%v) dlna=%v(%s) mdns=%v(%s.local) lan_only=%v shares=[%s]\n",
			cfg.FTPPort, cfg.FTPEnabled, cfg.HTTPPort, cfg.WebDAVEnabled,
			cfg.DLNAEnabled, cfg.DLNAShare, cfg.MDNSEnabled, cfg.MDNSHostname,
			cfg.LANOnly, strings.Join(names, ", "))
		return
	}

	EscapeAppCgroup()
	initLogger(*logFile)

	// Ensure default media directory exists
	for _, s := range cfg.Shares {
		if s.Name == "内网云盘" {
			_ = os.MkdirAll(s.Path, 0775)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	app := &App{
		cfgPath: *cfgPath,
		cfg:     cfg,
		vfs:     NewVFS(cfg.Shares),
	}

	cfgNotify := make(chan string, 4)
	go WatchDirFiles(ctx, []string{filepath.Dir(*cfgPath)}, func(_, name string) bool {
		return name == filepath.Base(*cfgPath)
	}, cfgNotify)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-cfgNotify:
				time.Sleep(250 * time.Millisecond)
				app.ReloadConfig()
			}
		}
	}()

	logf("INFO", "LanNAS v1.1 started (pid=%d ftp=:%d http/webdav=:%d dlna=%v mdns=%s.local lan_only=%v)",
		os.Getpid(), cfg.FTPPort, cfg.HTTPPort, cfg.DLNAEnabled, cfg.MDNSHostname, cfg.LANOnly)

	dlnaSrv := NewDLNAServer(app)
	httpSrv := NewHTTPServer(app, dlnaSrv, filepath.Join(filepath.Dir(*cfgPath), "clipboard.txt"))
	ftpSrv := NewFTPServer(app)

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		if err := ftpSrv.Run(ctx); err != nil {
			logf("ERROR", "FTP server exited: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		if err := httpSrv.Run(ctx); err != nil {
			logf("ERROR", "HTTP/WebDAV server exited: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		dlnaSrv.RunSSDP(ctx)
	}()
	go func() {
		defer wg.Done()
		RunMDNSResponder(ctx, app)
	}()

	<-ctx.Done()
	logf("INFO", "shutdown cleanly")
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}
