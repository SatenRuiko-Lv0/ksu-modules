package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type PowerSnapshot struct {
	Available       bool
	USBOnline       bool
	PDActive        bool
	USBRealType     string
	USBType         string
	USBVoltageV     float64
	USBInputCurrA   float64
	BatteryStatus   string
	Capacity        int
	BatteryCurrMA   int
	BatteryVoltageV float64
	TempC           float64
	BypassNodeVal   string // "0"=bypass active, "1"=charging allowed, ""=unavailable
}

func parseKVFile(path string) map[string]string {
	m := make(map[string]string)
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if idx := strings.IndexByte(line, '='); idx > 0 {
			m[line[:idx]] = line[idx+1:]
		}
	}
	return m
}

func readStrFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func atoiDefault(s string, def int) int {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return v
}

func ReadPowerSnapshotWithNode(bypassNode string) PowerSnapshot {
	var snap PowerSnapshot

	usb := parseKVFile("/sys/class/power_supply/usb/uevent")
	bat := parseKVFile("/sys/class/power_supply/battery/uevent")
	ac := parseKVFile("/sys/class/power_supply/ac/uevent")

	if len(bat) == 0 && len(usb) == 0 {
		return snap
	}
	snap.Available = true

	if usb["POWER_SUPPLY_ONLINE"] == "1" || usb["POWER_SUPPLY_PRESENT"] == "1" {
		snap.USBOnline = usb["POWER_SUPPLY_ONLINE"] == "1"
	} else if ac["POWER_SUPPLY_ONLINE"] == "1" {
		snap.USBOnline = true
	}

	snap.USBRealType = usb["POWER_SUPPLY_REAL_TYPE"]
	if snap.USBRealType == "" {
		snap.USBRealType = readStrFile("/sys/class/power_supply/usb/real_type")
	}
	snap.USBType = usb["POWER_SUPPLY_TYPE"]
	if snap.USBType == "" {
		snap.USBType = readStrFile("/sys/class/power_supply/usb/type")
	}
	if snap.USBRealType == "" {
		snap.USBRealType = snap.USBType
	}

	pdActiveVal := usb["POWER_SUPPLY_PD_ACTIVE"]
	if pdActiveVal == "" {
		pdActiveVal = readStrFile("/sys/class/power_supply/usb/pd_active")
	}
	rtUpper := strings.ToUpper(snap.USBRealType)
	if pdActiveVal == "1" || pdActiveVal == "2" || strings.Contains(rtUpper, "PD") {
		snap.PDActive = true
	}

	if v := atoiDefault(usb["POWER_SUPPLY_VOLTAGE_NOW"], 0); v > 0 {
		snap.USBVoltageV = float64(v) / 1e6
	}
	if c := atoiDefault(usb["POWER_SUPPLY_INPUT_CURRENT_NOW"], 0); c > 0 {
		snap.USBInputCurrA = float64(c) / 1e6
	}

	snap.BatteryStatus = bat["POWER_SUPPLY_STATUS"]
	if snap.BatteryStatus == "" {
		snap.BatteryStatus = readStrFile("/sys/class/power_supply/battery/status")
	}
	snap.Capacity = atoiDefault(bat["POWER_SUPPLY_CAPACITY"], -1)
	if cur := atoiDefault(bat["POWER_SUPPLY_CURRENT_NOW"], 0); cur != 0 {
		if cur > 10000 || cur < -10000 {
			snap.BatteryCurrMA = cur / 1000
		} else {
			snap.BatteryCurrMA = cur
		}
	}
	if bv := atoiDefault(bat["POWER_SUPPLY_VOLTAGE_NOW"], 0); bv > 0 {
		if bv > 10000 {
			snap.BatteryVoltageV = float64(bv) / 1e6
		} else {
			snap.BatteryVoltageV = float64(bv) / 1e3
		}
	}
	if t := atoiDefault(bat["POWER_SUPPLY_TEMP"], 0); t > 0 {
		snap.TempC = float64(t) / 10.0
	}

	if bypassNode == "" {
		bypassNode = "/sys/devices/virtual/oplus_chg/battery/mmi_charging_enable"
	}
	snap.BypassNodeVal = readStrFile(bypassNode)
	return snap
}

func ReadPowerSnapshot() PowerSnapshot {
	return ReadPowerSnapshotWithNode("/sys/devices/virtual/oplus_chg/battery/mmi_charging_enable")
}

func WriteBypassNode(bypassNode string, enableBypass bool) error {
	if bypassNode == "" {
		bypassNode = "/sys/devices/virtual/oplus_chg/battery/mmi_charging_enable"
	}
	val := "1" // charging enabled
	if enableBypass {
		val = "0" // charging stopped -> bypass power
	}
	return os.WriteFile(bypassNode, []byte(val), 0644)
}

func translateBatteryStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "not charging":
		return "已停充"
	case "charging":
		return "充电中"
	case "full":
		return "已充满"
	case "discharging":
		return "放电中"
	default:
		if strings.TrimSpace(status) == "" {
			return "未知"
		}
		return status
	}
}

func (p PowerSnapshot) ModeLabel() string {
	if !p.Available {
		return "未知"
	}
	if !p.USBOnline {
		return "🔋 电池供电"
	}
	if p.PDActive {
		if p.BypassNodeVal == "0" || strings.EqualFold(p.BatteryStatus, "Not charging") || p.BatteryCurrMA == 0 {
			return "🟢 PD 旁路停充"
		}
		if strings.EqualFold(p.BatteryStatus, "Full") {
			return "🟢 PD 满电保持"
		}
		return "⚡ PD 充电中"
	}
	proto := p.USBRealType
	if proto == "" {
		proto = "USB"
	}
	return fmt.Sprintf("⚠️ USB 直充（%s，非 PD）", proto)
}

func (p PowerSnapshot) PolicyLabel(policyMode string, lowPct, highPct int) string {
	switch policyMode {
	case "force_bypass":
		return "手动强制旁路"
	case "force_charge":
		return "手动强制充电"
	default:
		return fmt.Sprintf("自动控电（≤%d%% 充 / ≥%d%% 停）", lowPct, highPct)
	}
}

func (p PowerSnapshot) PolicyCompact(policyMode string, lowPct, highPct int) string {
	switch policyMode {
	case "force_bypass":
		return "强制旁路"
	case "force_charge":
		return "强制充电"
	default:
		return fmt.Sprintf("自动 %d-%d%%", lowPct, highPct)
	}
}

func (p PowerSnapshot) FormatInputCompact() string {
	if !p.USBOnline {
		return "未接外接电源"
	}
	watts := p.USBVoltageV * p.USBInputCurrA
	if watts > 0.1 {
		return fmt.Sprintf("%.1fV / %.2fA · %.1fW", p.USBVoltageV, p.USBInputCurrA, watts)
	}
	return fmt.Sprintf("%.1fV / %.2fA", p.USBVoltageV, p.USBInputCurrA)
}

func (p PowerSnapshot) FormatDetailWithPolicy(policyMode string, lowPct, highPct int) string {
	if !p.Available {
		return "未检测到 power_supply 节点"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<b>%s</b> · <b>%d%%</b>（%s）\n", esc(p.ModeLabel()), p.Capacity, esc(translateBatteryStatus(p.BatteryStatus)))
	if p.BypassNodeVal != "" {
		fmt.Fprintf(&b, "策略：%s\n", esc(p.PolicyLabel(policyMode, lowPct, highPct)))
	}
	if p.USBOnline {
		proto := p.USBRealType
		if proto == "" {
			proto = "USB"
		}
		fmt.Fprintf(&b, "外接：<code>%s</code> · <code>%s</code>\n", esc(proto), esc(p.FormatInputCompact()))
	} else {
		b.WriteString("外接：未连接（消耗电池中）\n")
	}
	fmt.Fprintf(&b, "电池：<code>%d mA</code> · <code>%.2fV</code> · <b>%.1f℃</b>", p.BatteryCurrMA, p.BatteryVoltageV, p.TempC)
	return b.String()
}

func (p PowerSnapshot) FormatDetail() string {
	return p.FormatDetailWithPolicy("auto", 40, 80)
}

type PowerMonitor struct {
	app *App

	mu               sync.Mutex
	debounceTimer    *time.Timer
	pdDroppedAlerted bool
	powerLostAlerted bool
	overTempAlerted  bool
	lowBatAlerted    bool
	highBatAlerted   bool
	seenPD           bool
	initialized      bool
}

func NewPowerMonitor(app *App) *PowerMonitor {
	st := app.state.Get()
	return &PowerMonitor{
		app:    app,
		seenPD: st.HasSeenPD,
	}
}

func (pm *PowerMonitor) SetManualBypassMode(ctx context.Context, mode string) (string, error) {
	cfg := pm.app.GetConfig()
	switch mode {
	case "force_bypass":
		if err := WriteBypassNode(cfg.BypassNode, true); err != nil {
			return "", err
		}
		_ = pm.app.state.Update(func(s *State) { s.BypassMode = "force_bypass" })
		logf("INFO", "bypass switched manually -> force_bypass (mmi_charging_enable=0)")
		return "🛡️ 已手动开启旁路供电（停止充电）", nil
	case "force_charge":
		if err := WriteBypassNode(cfg.BypassNode, false); err != nil {
			return "", err
		}
		_ = pm.app.state.Update(func(s *State) { s.BypassMode = "force_charge" })
		logf("INFO", "bypass switched manually -> force_charge (mmi_charging_enable=1)")
		return "⚡ 已手动恢复充电（关闭旁路）", nil
	case "auto":
		_ = pm.app.state.Update(func(s *State) { s.BypassMode = "auto" })
		pm.ApplyAutoBypass(ctx, false)
		logf("INFO", "bypass switched -> auto (%d%%-%d%%)", cfg.BypassDisablePct, cfg.BypassEnablePct)
		return fmt.Sprintf("🤖 已切回自动旁路模式（≤%d%% 充电，≥%d%% 旁路）", cfg.BypassDisablePct, cfg.BypassEnablePct), nil
	default:
		return "", fmt.Errorf("invalid bypass mode %q", mode)
	}
}

// ApplyAutoBypass enforces the 40%-80% charging hysteresis (replaces ShortX 开启旁路 / 关闭旁路).
// Runs zero-polling on every power_supply uevent and once on boot.
func (pm *PowerMonitor) ApplyAutoBypass(ctx context.Context, isBoot bool) {
	cfg := pm.app.GetConfig()
	if !cfg.AutoBypass {
		return
	}
	snap := ReadPowerSnapshotWithNode(cfg.BypassNode)
	if !snap.Available || snap.BypassNodeVal == "" || snap.Capacity < 0 {
		return
	}

	mode := pm.app.state.Get().BypassMode
	switch mode {
	case "force_bypass":
		if snap.BypassNodeVal != "0" {
			_ = WriteBypassNode(cfg.BypassNode, true)
		}
		return
	case "force_charge":
		if snap.BypassNodeVal != "1" {
			_ = WriteBypassNode(cfg.BypassNode, false)
		}
		return
	}

	// Automatic hysteresis mode (<= BypassDisablePct -> charge; >= BypassEnablePct -> bypass)
	if snap.Capacity >= cfg.BypassEnablePct {
		if snap.BypassNodeVal != "0" {
			if err := WriteBypassNode(cfg.BypassNode, true); err == nil {
				logf("INFO", "auto bypass enabled: battery=%d%% >= %d%% (mmi_charging_enable=0)", snap.Capacity, cfg.BypassEnablePct)
			}
		}
	} else if snap.Capacity <= cfg.BypassDisablePct {
		if snap.BypassNodeVal != "1" {
			if err := WriteBypassNode(cfg.BypassNode, false); err == nil {
				logf("INFO", "auto bypass disabled (charging): battery=%d%% <= %d%% (mmi_charging_enable=1)", snap.Capacity, cfg.BypassDisablePct)
			}
		}
	} else if isBoot && snap.Capacity > cfg.BypassDisablePct {
		// Smart boot guard: if > 40% on boot, keep bypass enabled to avoid unnecessary top-ups on reboot
		if snap.BypassNodeVal != "0" {
			if err := WriteBypassNode(cfg.BypassNode, true); err == nil {
				logf("INFO", "smart boot bypass enabled: battery=%d%% (> %d%%)", snap.Capacity, cfg.BypassDisablePct)
			}
		}
	}
}

func (pm *PowerMonitor) Run(ctx context.Context) {
	cfg := pm.app.GetConfig()
	snap := ReadPowerSnapshotWithNode(cfg.BypassNode)
	pm.mu.Lock()
	if snap.USBOnline && snap.PDActive {
		pm.seenPD = true
		_ = pm.app.state.Update(func(s *State) { s.HasSeenPD = true })
	}
	pm.initialized = true
	pm.mu.Unlock()

	time.AfterFunc(10*time.Second, func() {
		select {
		case <-ctx.Done():
			return
		default:
			pm.evaluate(ctx)
		}
	})

	events := make(chan struct{}, 16)
	go WatchPowerSupplyUevents(ctx, events)

	for {
		select {
		case <-ctx.Done():
			pm.mu.Lock()
			if pm.debounceTimer != nil {
				pm.debounceTimer.Stop()
			}
			pm.mu.Unlock()
			return
		case <-events:
			// Apply 40%-80% bypass hysteresis immediately on battery uevent
			pm.ApplyAutoBypass(ctx, false)

			cfg := pm.app.GetConfig()
			if !cfg.PowerMonitor {
				continue
			}
			delay := time.Duration(cfg.PowerDebounceSec) * time.Second
			if delay < 2*time.Second {
				delay = 2 * time.Second
			}
			pm.mu.Lock()
			if pm.debounceTimer != nil {
				pm.debounceTimer.Stop()
			}
			pm.debounceTimer = time.AfterFunc(delay, func() {
				pm.evaluate(ctx)
			})
			pm.mu.Unlock()
		}
	}
}

func (pm *PowerMonitor) evaluate(ctx context.Context) {
	cfg := pm.app.GetConfig()
	if !cfg.PowerMonitor {
		return
	}
	snap := ReadPowerSnapshotWithNode(cfg.BypassNode)
	if !snap.Available {
		return
	}
	mode := pm.app.state.Get().BypassMode
	detail := snap.FormatDetailWithPolicy(mode, cfg.BypassDisablePct, cfg.BypassEnablePct)

	var alerts []string

	pm.mu.Lock()
	if snap.USBOnline && snap.PDActive {
		if !pm.seenPD {
			pm.seenPD = true
			_ = pm.app.state.Update(func(s *State) { s.HasSeenPD = true })
		}
		if pm.pdDroppedAlerted {
			pm.pdDroppedAlerted = false
			alerts = append(alerts, fmt.Sprintf("🟢 <b>%s · 已恢复 PD 旁路供电</b>\n<blockquote>%s</blockquote>", esc(cfg.DeviceName), detail))
		}
		if pm.powerLostAlerted {
			pm.powerLostAlerted = false
			alerts = append(alerts, fmt.Sprintf("🟢 <b>%s · 外接供电已恢复</b>\n<blockquote>%s</blockquote>", esc(cfg.DeviceName), detail))
		}
	} else if snap.USBOnline && !snap.PDActive {
		if pm.powerLostAlerted {
			pm.powerLostAlerted = false
		}
		if cfg.PDDropAlert && !pm.pdDroppedAlerted {
			pm.pdDroppedAlerted = true
			alerts = append(alerts, fmt.Sprintf(
				"🚨 <b>%s · PD 旁路掉回 USB 直充</b>\n<blockquote>%s</blockquote>\n<i>拓展坞已退回普通 USB 供电，建议检查或重插 PD 口。</i>",
				esc(cfg.DeviceName), detail,
			))
		}
	} else {
		pm.pdDroppedAlerted = false
		if cfg.PowerLostAlert && !pm.powerLostAlerted {
			pm.powerLostAlerted = true
			alerts = append(alerts, fmt.Sprintf(
				"⚠️ <b>%s · 外接电源已断开</b>\n<blockquote>%s</blockquote>",
				esc(cfg.DeviceName), detail,
			))
		}
	}

	if cfg.HighBatteryAlertPct > 0 {
		isOvercharging := snap.USBOnline && strings.EqualFold(snap.BatteryStatus, "Charging") && snap.Capacity >= cfg.HighBatteryAlertPct
		if isOvercharging && !pm.highBatAlerted {
			pm.highBatAlerted = true
			alerts = append(alerts, fmt.Sprintf(
				"⚠️ <b>%s · 旁路限电可能失效（已充至 %d%%）</b>\n<blockquote>%s</blockquote>",
				esc(cfg.DeviceName), snap.Capacity, detail,
			))
		} else if pm.highBatAlerted && (!strings.EqualFold(snap.BatteryStatus, "Charging") || snap.Capacity <= cfg.HighBatteryAlertPct-5) {
			pm.highBatAlerted = false
		}
	}

	if cfg.TempAlertC > 0 {
		if snap.TempC >= cfg.TempAlertC && !pm.overTempAlerted {
			pm.overTempAlerted = true
			alerts = append(alerts, fmt.Sprintf(
				"🔥 <b>%s · 电池温度过高（%.1f℃）</b>\n<blockquote>%s</blockquote>",
				esc(cfg.DeviceName), snap.TempC, detail,
			))
		} else if pm.overTempAlerted && snap.TempC > 0 && snap.TempC <= cfg.TempAlertC-2.5 {
			pm.overTempAlerted = false
			alerts = append(alerts, fmt.Sprintf(
				"❄️ <b>%s · 电池温度已回落正常（%.1f℃）</b>",
				esc(cfg.DeviceName), snap.TempC,
			))
		}
	}

	if cfg.LowBatteryAlertPct > 0 && snap.Capacity >= 0 {
		if snap.Capacity <= cfg.LowBatteryAlertPct && !pm.lowBatAlerted {
			pm.lowBatAlerted = true
			alerts = append(alerts, fmt.Sprintf(
				"🪫 <b>%s · 电量过低（%d%%）</b>\n<blockquote>%s</blockquote>",
				esc(cfg.DeviceName), snap.Capacity, detail,
			))
		} else if pm.lowBatAlerted && snap.Capacity >= cfg.LowBatteryAlertPct+5 {
			pm.lowBatAlerted = false
		}
	}
	pm.mu.Unlock()

	for _, msg := range alerts {
		logf("INFO", "power alert triggered")
		pm.app.SendAlert(ctx, msg)
	}
}
