package main

import (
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
	defaultDataDir = "/data/adb/v6punch"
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
	line := fmt.Sprintf("%s [%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), level, fmt.Sprintf(format, args...))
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
	if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600); err == nil {
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
}

func main() {
	_ = os.Chdir("/")
	_ = os.Setenv("TZ", "Asia/Shanghai")
	time.Local = time.FixedZone("CST", 8*3600)
	escapeAppCgroup()

	cfgPath := flag.String("config", filepath.Join(defaultDataDir, "config.yaml"), "path to config.yaml")
	logFile := flag.String("log", filepath.Join(defaultDataDir, "run.log"), "path to run.log")
	doCheck := flag.Bool("check", false, "validate config and print summary")
	doProbe := flag.Bool("probe", false, "run synchronized UDP + TCP simultaneous-open probe")
	flag.Parse()

	cfg, err := LoadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: load %s: %v\n", *cfgPath, err)
		os.Exit(1)
	}

	if *doCheck {
		iface, ip6 := DetectLocalWANIPv6(context.Background())
		fmt.Printf("role=%s protocol=%s wan=%s(%s):%d <-> peer=%s:%d local_listen=%s udp_target=%s tcp_target=%s mark=0x%x\n",
			cfg.Role, cfg.Protocol, iface, ip6, cfg.WANPort, cfg.PeerHost, cfg.PeerPort,
			cfg.LocalListen, cfg.LocalTarget, cfg.TCPLocalTarget, cfg.RoutingMark)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	if *doProbe {
		RunDualProbe(ctx, cfg)
		return
	}

	initLogger(*logFile)
	logf("INFO", "V6Punch v1.6 started (pid=%d role=%s proto=%s wan_port=%d peer=%s:%d)",
		os.Getpid(), cfg.Role, cfg.Protocol, cfg.WANPort, cfg.PeerHost, cfg.PeerPort)

	cfgChanged := make(chan struct{}, 2)
	go WatchConfigFile(ctx, *cfgPath, cfgChanged)

	netChanged := make(chan struct{}, 2)
	go WatchIPv6AddrChanges(ctx, netChanged)

	for {
		runCtx, runCancel := context.WithCancel(ctx)
		iface, boundIP6 := DetectLocalWANIPv6(runCtx)
		resolver := NewPeerResolver(cfg.PeerHost, cfg.DoHURL, cfg.RoutingMark)
		go func() {
			pctx, pcancel := context.WithTimeout(runCtx, 5*time.Second)
			defer pcancel()
			_, _ = resolver.Resolve(pctx, 0)
		}()

		errCh := make(chan error, 1)
		go func(c Config, lip string) {
			switch {
			case c.Protocol == "both" && c.Role == "server":
				errCh <- RunUDPServer(runCtx, c, resolver, lip, true)
			case c.Protocol == "both" && c.Role == "client":
				errCh <- RunUDPClient(runCtx, c, resolver, lip, true)
			case c.Protocol == "udp" && c.Role == "server":
				errCh <- RunUDPServer(runCtx, c, resolver, lip, false)
			case c.Protocol == "udp" && c.Role == "client":
				errCh <- RunUDPClient(runCtx, c, resolver, lip, false)
			case c.Protocol == "tcp" && c.Role == "server":
				errCh <- RunTCPServer(runCtx, c, resolver)
			case c.Protocol == "tcp" && c.Role == "client":
				errCh <- RunTCPClient(runCtx, c, resolver)
			default:
				errCh <- fmt.Errorf("invalid role/protocol: %s/%s", c.Role, c.Protocol)
			}
		}(cfg, boundIP6)

	watchLoop:
		for {
			select {
			case <-ctx.Done():
				runCancel()
				<-errCh
				logf("INFO", "shutdown cleanly")
				return
			case <-cfgChanged:
				time.Sleep(300 * time.Millisecond)
				if newCfg, err := LoadConfig(*cfgPath); err == nil {
					logf("INFO", "config.yaml changed, hot-restarting engine (role=%s proto=%s wan=%d peer=%s:%d)",
						newCfg.Role, newCfg.Protocol, newCfg.WANPort, newCfg.PeerHost, newCfg.PeerPort)
					cfg = newCfg
					runCancel()
					<-errCh
					break watchLoop
				} else {
					logf("WARN", "config reload ignored (invalid): %v", err)
				}
			case <-netChanged:
				// Debounce RA/SLAAC bursts; only rebind if the primary global WAN IPv6 actually changed!
				select {
				case <-ctx.Done():
					runCancel()
					<-errCh
					logf("INFO", "shutdown cleanly")
					return
				case <-time.After(800 * time.Millisecond):
				}
				// Drain any coalesced netlink events
				for {
					select {
					case <-netChanged:
					default:
						goto checkIP
					}
				}
			checkIP:
				newIface, newIP6 := DetectLocalWANIPv6(ctx)
				if newIP6 != "" && (newIP6 != boundIP6 || newIface != iface) {
					logf("INFO", "WAN IPv6 changed (%s %s -> %s %s), rebinding cleanly", iface, boundIP6, newIface, newIP6)
					runCancel()
					<-errCh
					break watchLoop
				}
			case err := <-errCh:
				runCancel()
				if err != nil && ctx.Err() == nil {
					logf("ERROR", "engine exited: %v (retrying in 2s)", err)
					select {
					case <-ctx.Done():
						return
					case <-time.After(2 * time.Second):
					}
				}
				break watchLoop
			}
		}
	}
}
