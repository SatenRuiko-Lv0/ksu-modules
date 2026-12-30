package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type UnattendedGuard struct {
	app     *App
	dexPath string

	mu             sync.Mutex
	cpuTempAlerted bool
	locAlerted     bool
	lastHotspotTry time.Time
	backlightPath  string
	backlightInit  bool
}

func NewUnattendedGuard(app *App, dexPath string) *UnattendedGuard {
	return &UnattendedGuard{
		app:     app,
		dexPath: dexPath,
	}
}

func (g *UnattendedGuard) Run(ctx context.Context) {
	g.runBootTasks(ctx)

	// Ultra-lightweight 60s periodic guard (~0.02% idle CPU, zero wake-locks)
	tick := time.NewTicker(60 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			g.periodicTick(ctx)
		}
	}
}

func (g *UnattendedGuard) runBootTasks(ctx context.Context) {
	for i := 0; i < 60; i++ {
		if cmdOut(ctx, 2*time.Second, "/system/bin/getprop", "sys.boot_completed") == "1" {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(1 * time.Second):
		}
	}

	// On cold boot (uptime < 90s), let SystemUI / Tethering / Wi-Fi settle ~10s before firing
	isColdBoot := readUptimeSec() < 90
	if isColdBoot {
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}

	cfg := g.app.GetConfig()

	if cfg.AutoADBTCPPort > 0 {
		g.EnsureADBTCP(ctx, cfg.AutoADBTCPPort, false)
	}
	if g.app.power != nil {
		g.app.power.ApplyAutoBypass(ctx, true)
	}
	if cfg.WirelessGuard {
		g.checkWirelessGuard(ctx)
	}
	if strings.TrimSpace(cfg.KeepFloatService) != "" {
		g.ensureFloatService(ctx, strings.TrimSpace(cfg.KeepFloatService))
	}
	g.restorePreferredRadio(ctx)

	// Cold-boot safety second pass at +30s in case Tethering, RIL/Modem or SystemUI overlay settled late
	if isColdBoot {
		go func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
			}
			c := g.app.GetConfig()
			if c.AutoADBTCPPort > 0 {
				g.EnsureADBTCP(ctx, c.AutoADBTCPPort, false)
			}
			if c.WirelessGuard {
				g.checkWirelessGuard(ctx)
			}
			if strings.TrimSpace(c.KeepFloatService) != "" {
				g.ensureFloatService(ctx, strings.TrimSpace(c.KeepFloatService))
			}
			g.restorePreferredRadio(ctx)
		}()
	}
}

func (g *UnattendedGuard) restorePreferredRadio(ctx context.Context) {
	pref := NormalizeRadioMode(g.app.state.Get().PreferredRadioMode)
	if pref == "" {
		// Seed explicit non-default lock (4g or 5g) once if user had already locked it before upgrade
		cur := ReadCurrentAllowedMode(ctx)
		if cur == "4g" || cur == "5g" {
			_ = g.app.state.Update(func(s *State) {
				if s.PreferredRadioMode == "" {
					s.PreferredRadioMode = cur
				}
			})
			logf("INFO", "recorded current explicit SIM0 lock (%s) as preferred boot mode", cur)
		}
		return
	}
	_, _ = EnsurePreferredNetworkMode(ctx, pref)
}

func buildADBFirewallScript(port int) string {
	if port <= 0 || port > 65535 {
		return ""
	}
	return fmt.Sprintf(`port=%d
for bin in /system/bin/iptables /system/bin/ip6tables; do
  [ -x "$bin" ] || continue
  "$bin" -w 3 -N TG_GUARD_ADB 2>/dev/null || true
  "$bin" -w 3 -F TG_GUARD_ADB
  "$bin" -w 3 -A TG_GUARD_ADB -i rmnet+ -j DROP
  "$bin" -w 3 -A TG_GUARD_ADB -i ccmni+ -j DROP
  "$bin" -w 3 -A TG_GUARD_ADB -i pdp+ -j DROP
  if [ "$bin" = "/system/bin/iptables" ]; then
    "$bin" -w 3 -A TG_GUARD_ADB -s 127.0.0.0/8 -j RETURN
    "$bin" -w 3 -A TG_GUARD_ADB -s 10.0.0.0/8 -j RETURN
    "$bin" -w 3 -A TG_GUARD_ADB -s 172.16.0.0/12 -j RETURN
    "$bin" -w 3 -A TG_GUARD_ADB -s 192.168.0.0/16 -j RETURN
    "$bin" -w 3 -A TG_GUARD_ADB -s 169.254.0.0/16 -j RETURN
    "$bin" -w 3 -A TG_GUARD_ADB -s 100.64.0.0/10 -j RETURN
  else
    "$bin" -w 3 -A TG_GUARD_ADB -s ::1/128 -j RETURN
    "$bin" -w 3 -A TG_GUARD_ADB -s fc00::/7 -j RETURN
    "$bin" -w 3 -A TG_GUARD_ADB -s fe80::/10 -j RETURN
  fi
  "$bin" -w 3 -A TG_GUARD_ADB -j DROP
  "$bin" -w 3 -C INPUT -p tcp --dport "$port" -j TG_GUARD_ADB 2>/dev/null || \
    "$bin" -w 3 -I INPUT 1 -p tcp --dport "$port" -j TG_GUARD_ADB
done`, port)
}

func (g *UnattendedGuard) EnsureADBFirewall(ctx context.Context, port int) {
	script := buildADBFirewallScript(port)
	if script == "" {
		return
	}
	out := cmdOut(ctx, 5*time.Second, "/system/bin/sh", "-c", script)
	if out != "" {
		logf("WARN", "ADB firewall :%d output: %s", port, out)
		return
	}
	logf("INFO", "ensured ADB TCP :%d WAN firewall (LAN/loopback only, rmnet+ & public IPv4/IPv6 dropped)", port)
}

func (g *UnattendedGuard) EnsureADBTCP(ctx context.Context, port int, forceRestart bool) (bool, string) {
	want := strconv.Itoa(port)
	g.EnsureADBFirewall(ctx, port)
	cur := cmdOut(ctx, 2*time.Second, "/system/bin/getprop", "service.adb.tcp.port")
	adbdUp := cmdOut(ctx, 2*time.Second, "/system/bin/pidof", "adbd") != ""
	if !forceRestart && cur == want && adbdUp {
		return false, fmt.Sprintf("ADB TCP :%s 已运行（公网已隔离）", want)
	}
	_ = cmdOut(ctx, 3*time.Second, "/system/bin/setprop", "service.adb.tcp.port", want)
	_ = cmdOut(ctx, 3*time.Second, "/system/bin/stop", "adbd")
	time.Sleep(300 * time.Millisecond)
	_ = cmdOut(ctx, 3*time.Second, "/system/bin/start", "adbd")
	logf("INFO", "enabled wireless ADB TCP on port %s (force=%v)", want, forceRestart)
	return true, fmt.Sprintf("已开启无线 ADB TCP :%s（仅限内网，公网已隔离）", want)
}

func (g *UnattendedGuard) ensureFloatService(ctx context.Context, component string) {
	pkg := component
	if idx := strings.IndexByte(component, '/'); idx > 0 {
		pkg = component[:idx]
	}
	out := cmdOut(ctx, 3*time.Second, "/system/bin/dumpsys", "activity", "services", pkg)
	if strings.Contains(out, "FloatService") && strings.Contains(out, "isForeground=true") {
		return
	}
	res := cmdOut(ctx, 4*time.Second, "/system/bin/am", "start-foreground-service", "-n", component)
	if strings.Contains(strings.ToLower(res), "error") || strings.Contains(strings.ToLower(res), "securityexception") {
		logf("WARN", "silent start-foreground-service %s returned: %s", component, res)
		return
	}
	logf("INFO", "silently ensured float service: %s", component)
}

func (g *UnattendedGuard) periodicTick(ctx context.Context) {
	cfg := g.app.GetConfig()
	if cfg.WirelessGuard {
		g.checkWirelessGuard(ctx)
	}
	if cfg.AutoScreenOffSec > 0 {
		g.checkAutoScreenOff(ctx, cfg.AutoScreenOffSec)
	}
	if cfg.CPUTempAlertC > 0 {
		g.checkCPUThermal(ctx, cfg.CPUTempAlertC)
	}
	if cfg.LocationAlertEnabled && cfg.LocationAlertMeters > 0 {
		g.checkLocationFence(ctx, cfg.LocationAlertMeters)
	}
}

// isHotspotIfaceUp checks wlan2 / ap_br_wlan2 purely via Go netlink/syscall (0 subprocesses, ~0.05ms).
func isHotspotIfaceUp() bool {
	for _, name := range []string{"wlan2", "ap_br_wlan2"} {
		ifc, err := net.InterfaceByName(name)
		if err != nil || ifc.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				return true
			}
		}
	}
	return false
}

// checkWirelessGuard batches all state queries into ONE shell invocation (instead of 7 separate fork+execs).
func (g *UnattendedGuard) checkWirelessGuard(ctx context.Context) {
	cfg := g.app.GetConfig()
	var fixed []string

	// 1. Batched single-shot state probe (runs only once per 60s)
	probe := cmdOut(ctx, 4*time.Second, "/system/bin/sh", "-c",
		`printf 'apm=%s\ndata=%s\nwifi=%s\nbt=%s\nloc=%s\nnfc=%s\n' `+
			`"$(/system/bin/settings get global airplane_mode_on 2>/dev/null)" `+
			`"$(/system/bin/settings get global mobile_data 2>/dev/null)" `+
			`"$(/system/bin/settings get global wifi_on 2>/dev/null)" `+
			`"$(/system/bin/settings get global bluetooth_on 2>/dev/null)" `+
			`"$(/system/bin/cmd location is-location-enabled 2>/dev/null)" `+
			`"$(/system/bin/dumpsys nfc 2>/dev/null | grep -m1 'mState=')"`)
	st := make(map[string]string, 6)
	for _, line := range strings.Split(probe, "\n") {
		if eq := strings.IndexByte(line, '='); eq > 0 {
			st[line[:eq]] = strings.TrimSpace(line[eq+1:])
		}
	}

	if cfg.GuardDisableAirplane && st["apm"] == "1" {
		_ = cmdOut(ctx, 3*time.Second, "/system/bin/cmd", "connectivity", "airplane-mode", "disable")
		fixed = append(fixed, "关闭飞行模式")
	}
	if cfg.GuardKeepData && st["data"] == "0" {
		_ = cmdOut(ctx, 3*time.Second, "/system/bin/svc", "data", "enable")
		fixed = append(fixed, "开启移动数据")
	}
	if cfg.GuardKeepWifi && st["wifi"] == "0" {
		_ = cmdOut(ctx, 3*time.Second, "/system/bin/cmd", "wifi", "set-wifi-enabled", "enabled")
		fixed = append(fixed, "开启Wi-Fi")
	}
	if cfg.GuardKeepLocation && st["loc"] == "false" {
		_ = cmdOut(ctx, 3*time.Second, "/system/bin/cmd", "location", "set-location-enabled", "true")
		fixed = append(fixed, "开启定位")
	}
	if cfg.GuardDisableBT && st["bt"] == "1" {
		_ = cmdOut(ctx, 3*time.Second, "/system/bin/cmd", "bluetooth_manager", "disable")
		fixed = append(fixed, "关闭蓝牙")
	}
	if cfg.GuardDisableNFC && strings.Contains(st["nfc"], "mState=on") {
		_ = cmdOut(ctx, 3*time.Second, "/system/bin/svc", "nfc", "disable")
		fixed = append(fixed, "关闭NFC")
	}
	if cfg.GuardKeepHotspot && !isHotspotIfaceUp() {
		g.mu.Lock()
		canTry := time.Since(g.lastHotspotTry) > 45*time.Second
		if canTry {
			g.lastHotspotTry = time.Now()
		}
		g.mu.Unlock()
		if canTry && g.dexPath != "" {
			if _, err := os.Stat(g.dexPath); err == nil {
				res := cmdOut(ctx, 10*time.Second, "/system/bin/sh", "-c",
					fmt.Sprintf(`cd / && CLASSPATH=%q /system/bin/app_process /system/bin SmsCtl start-hotspot com.android.shell`, g.dexPath))
				logf("INFO", "wireless guard attempted hotspot recovery: %s", res)
				fixed = append(fixed, "拉起热点")
			}
		}
	}

	if len(fixed) > 0 {
		logf("INFO", "wireless guard auto-healed: %s", strings.Join(fixed, ", "))
	}
}

var reWakeAgo = regexp.MustCompile(`mLastWakeTime=\d+\s+\((\d+)\s+ms ago\)`)

func (g *UnattendedGuard) isScreenDefinitelyOff() bool {
	g.mu.Lock()
	if !g.backlightInit {
		g.backlightInit = true
		if matches, err := filepath.Glob("/sys/class/backlight/*/brightness"); err == nil && len(matches) > 0 {
			g.backlightPath = matches[0]
		} else if _, err := os.Stat("/sys/class/leds/lcd-backlight/brightness"); err == nil {
			g.backlightPath = "/sys/class/leds/lcd-backlight/brightness"
		}
	}
	p := g.backlightPath
	g.mu.Unlock()
	if p == "" {
		return false
	}
	return readStrFile(p) == "0"
}

func (g *UnattendedGuard) checkAutoScreenOff(ctx context.Context, limitSec int) {
	// Zero-subprocess fast path: 99.9% of the time the hotspot screen is already off!
	if g.isScreenDefinitelyOff() {
		return
	}
	out := cmdOut(ctx, 2*time.Second, "/system/bin/sh", "-c",
		`dumpsys power 2>/dev/null | grep -E "mWakefulness=|mLastWakeTime=" | head -n 4`)
	if !strings.Contains(out, "mWakefulness=Awake") {
		return
	}
	m := reWakeAgo.FindStringSubmatch(out)
	if len(m) < 2 {
		return
	}
	ms, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return
	}
	if ms >= int64(limitSec)*1000 {
		_ = cmdOut(ctx, 2*time.Second, "/system/bin/input", "keyevent", "223")
		logf("INFO", "auto screen-off triggered after %ds awake", ms/1000)
	}
}

func (g *UnattendedGuard) SleepScreenNow(ctx context.Context) {
	_ = cmdOut(ctx, 2*time.Second, "/system/bin/input", "keyevent", "223")
}

func (g *UnattendedGuard) checkCPUThermal(ctx context.Context, threshC float64) {
	th := ReadThermalSnapshot()
	if th.CPUMaxC <= 0 {
		return
	}
	cfg := g.app.GetConfig()
	var alert string
	g.mu.Lock()
	if th.CPUMaxC >= threshC && !g.cpuTempAlerted {
		g.cpuTempAlerted = true
		alert = fmt.Sprintf("🔥 <b>[%s] CPU 核心温度过高（%.1f℃ ≥ %.1f℃）</b>\n温控：%s",
			esc(cfg.DeviceName), th.CPUMaxC, threshC, th.FormatLine())
	} else if g.cpuTempAlerted && th.CPUMaxC <= threshC-5.0 {
		g.cpuTempAlerted = false
		alert = fmt.Sprintf("❄️ <b>[%s] CPU 温度已回落正常（%.1f℃）</b>",
			esc(cfg.DeviceName), th.CPUMaxC)
	}
	g.mu.Unlock()
	if alert != "" {
		g.app.SendAlert(ctx, alert)
	}
}

func (g *UnattendedGuard) checkLocationFence(ctx context.Context, maxMeters float64) {
	loc := ReadLocationSnapshot(ctx, g.dexPath)
	if !loc.Available {
		return
	}
	st := g.app.state.Get()
	if st.AnchorLat == 0 && st.AnchorLon == 0 {
		_ = g.app.state.Update(func(s *State) {
			s.AnchorLat = loc.Lat
			s.AnchorLon = loc.Lon
		})
		return
	}
	dist := HaversineMeters(st.AnchorLat, st.AnchorLon, loc.Lat, loc.Lon)
	cfg := g.app.GetConfig()
	g.mu.Lock()
	if dist >= maxMeters && !g.locAlerted {
		g.locAlerted = true
		g.mu.Unlock()
		_, _ = g.app.tg.SendLocation(ctx, cfg.ChatID, cfg.ThreadID, loc.Lat, loc.Lon, loc.AccuracyM)
		g.app.SendAlert(ctx, fmt.Sprintf("🚨 <b>[%s] 检测到位置变动（偏离约 %.0f 米）</b>\n%s",
			esc(cfg.DeviceName), dist, loc.FormatHTML(cfg.DeviceName)))
		return
	} else if g.locAlerted && dist < maxMeters*0.6 {
		g.locAlerted = false
	}
	g.mu.Unlock()
}

func findLanNASCtl() string {
	for _, p := range []string{
		"/data/adb/modules/lannas/lannas_ctl.sh",
		"/data/adb/modules_update/lannas/lannas_ctl.sh",
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func GetLanNASStatus() string {
	ctl := findLanNASCtl()
	if ctl == "" {
		return "⚪ 未安装"
	}
	return readProcSummary("/data/adb/lannas/lannas.pid", "lannas")
}

func ControlLanNAS(ctx context.Context, action string) (string, error) {
	ctl := findLanNASCtl()
	if ctl == "" {
		return "", fmt.Errorf("未检测到 LanNAS 模块")
	}
	out := cmdOut(ctx, 6*time.Second, "/system/bin/sh", ctl, action)
	return out, nil
}
