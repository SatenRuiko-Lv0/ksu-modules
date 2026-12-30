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
	defaultDataDir = "/data/adb/tg_guard"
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
	dexPath string
	cfgMu   sync.RWMutex
	cfg     Config

	state   *StateStore
	tg      *TGClient
	sms     *SMSWatcher
	power   *PowerMonitor
	netRate *NetRateTracker
	guard   *UnattendedGuard
	bot     *BotController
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
	if a.tg != nil {
		a.tg.UpdateConfig(cfg.BotToken, cfg.APIBase, cfg.APIBaseFallback)
	}
	logf("INFO", "config reloaded (device=%s sms_fwd=%v bypass=%v[%d-%d] wireless_guard=%v screen_off=%ds adb=%d loc_alert=%v)",
		cfg.DeviceName, cfg.SMSForward, cfg.AutoBypass, cfg.BypassDisablePct, cfg.BypassEnablePct,
		cfg.WirelessGuard, cfg.AutoScreenOffSec, cfg.AutoADBTCPPort, cfg.LocationAlertEnabled)
}

func (a *App) SendPrimary(ctx context.Context, htmlText string, markup any) error {
	_, err := a.SendPrimaryWithID(ctx, htmlText, markup)
	return err
}

func (a *App) SendPrimaryWithID(ctx context.Context, htmlText string, markup any) (int64, error) {
	cfg := a.GetConfig()
	return a.tg.SendHTML(ctx, cfg.ChatID, cfg.ThreadID, htmlText, markup)
}

func (a *App) SendAlert(ctx context.Context, htmlText string) {
	backoff := 2 * time.Second
	for i := 0; i < 6; i++ {
		if err := a.SendPrimary(ctx, htmlText, nil); err == nil {
			return
		} else {
			logf("WARN", "send alert attempt %d failed: %v", i+1, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
			backoff *= 2
		}
	}
}

func stripHTMLForCLI(s string) string {
	r := strings.NewReplacer("<b>", "", "</b>", "", "<code>", "", "</code>", "", "<i>", "", "</i>", "", "<blockquote>", "", "</blockquote>", "")
	return r.Replace(s)
}

func main() {
	_ = os.Chdir("/")
	_ = os.Setenv("TZ", "Asia/Shanghai")
	time.Local = time.FixedZone("CST", 8*3600)

	cfgPath := flag.String("config", filepath.Join(defaultDataDir, "config.yaml"), "path to config.yaml")
	statePath := flag.String("state", filepath.Join(defaultDataDir, "state.json"), "path to state.json")
	logFile := flag.String("log", filepath.Join(defaultDataDir, "run.log"), "path to run.log")
	dexPath := flag.String("dex", "/data/adb/modules/tg_guard/sms_ctl.dex", "path to sms_ctl.dex")
	doCheck := flag.Bool("check", false, "validate config and exit")
	doStatus := flag.Bool("status", false, "print status summary to stdout and exit")
	doRadio := flag.Bool("radio", false, "print live 4G/5G RF metrics and exit")
	doLoc := flag.Bool("loc", false, "print live location diagnostics and exit")
	flag.Parse()

	if *doStatus {
		cfg, _ := LoadConfig(*cfgPath)
		st := NewStateStore(*statePath).Get()
		fmt.Println(stripHTMLForCLI(BuildStatusHTML(context.Background(), cfg, st.BypassMode, NetRateSnapshot{})))
		return
	}
	if *doRadio {
		cfg, _ := LoadConfig(*cfgPath)
		r := ReadRadioSnapshot(context.Background())
		fmt.Println(stripHTMLForCLI(r.FormatDetail(cfg.DeviceName)))
		return
	}
	if *doLoc {
		loc := ReadLocationSnapshot(context.Background(), *dexPath)
		fmt.Printf("available=%v provider=%s coarse=%v acc=%.1f age=%.0fs has_precision=%v\n",
			loc.Available, loc.Provider, loc.Coarse, loc.AccuracyM, loc.AgeSec,
			loc.Available && !loc.Coarse)
		return
	}

	// Escape caller app cgroup (e.g. ColorOS Hans freezer when started from KSU Manager / MT Terminal)
	EscapeAppCgroup()

	cfg, err := LoadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: failed to load %s: %v\n", *cfgPath, err)
		os.Exit(1)
	}
	if *doCheck {
		fmt.Printf("config=%s configured=%v device=%s chat_id=%d allowed_users=%v sms_fwd=%v bypass=%v[%d-%d] wireless_guard=%v adb=%d loc_alert=%v\n",
			*cfgPath, cfg.IsConfigured(), cfg.DeviceName, cfg.ChatID, cfg.AllowedUserIDs,
			cfg.SMSForward, cfg.AutoBypass, cfg.BypassDisablePct, cfg.BypassEnablePct,
			cfg.WirelessGuard, cfg.AutoADBTCPPort, cfg.LocationAlertEnabled)
		if !cfg.IsConfigured() {
			os.Exit(2)
		}
		return
	}

	initLogger(*logFile)
	if !cfg.IsConfigured() {
		logf("WARN", "bot_token or chat_id not configured in %s; waiting for config edit via inotify", *cfgPath)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	if !cfg.IsConfigured() {
		cfgNotify := make(chan string, 4)
		go WatchDirFiles(ctx, []string{filepath.Dir(*cfgPath)}, func(_, name string) bool {
			return name == filepath.Base(*cfgPath)
		}, cfgNotify)
		for !cfg.IsConfigured() {
			select {
			case <-ctx.Done():
				return
			case <-cfgNotify:
				time.Sleep(200 * time.Millisecond)
				if c, err := LoadConfig(*cfgPath); err == nil {
					cfg = c
				}
			}
		}
		logf("INFO", "config populated, starting TG Guard services")
	}

	app := &App{
		cfgPath: *cfgPath,
		dexPath: *dexPath,
		cfg:     cfg,
		state:   NewStateStore(*statePath),
		tg:      NewTGClient(cfg.BotToken, cfg.APIBase, cfg.APIBaseFallback),
		netRate: NewNetRateTracker(),
	}
	app.sms = NewSMSWatcher(app, *dexPath)
	app.power = NewPowerMonitor(app)
	app.guard = NewUnattendedGuard(app, *dexPath)
	app.bot = NewBotController(app)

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

	logf("INFO", "TG Guard v2.5 started (pid=%d device=%s bypass=%v[%d-%d] wireless_guard=%v adb=%d)",
		os.Getpid(), cfg.DeviceName, cfg.AutoBypass, cfg.BypassDisablePct, cfg.BypassEnablePct, cfg.WirelessGuard, cfg.AutoADBTCPPort)

	var wg sync.WaitGroup
	wg.Add(5)
	go func() { defer wg.Done(); app.sms.Run(ctx) }()
	go func() { defer wg.Done(); app.power.Run(ctx) }()
	go func() { defer wg.Done(); app.netRate.Run(ctx) }()
	go func() { defer wg.Done(); app.guard.Run(ctx) }()
	go func() { defer wg.Done(); app.bot.Run(ctx) }()

	<-ctx.Done()
	logf("INFO", "shutdown signal received, exiting cleanly")
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}
