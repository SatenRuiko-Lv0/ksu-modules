package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func cmdOut(ctx context.Context, timeout time.Duration, name string, args ...string) string {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := exec.CommandContext(cctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func readUptime() string {
	raw := readStrFile("/proc/uptime")
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return "未知"
	}
	secF, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return "未知"
	}
	sec := int64(secF)
	days := sec / 86400
	hours := (sec % 86400) / 3600
	mins := (sec % 3600) / 60
	if days > 0 {
		return fmt.Sprintf("%d天 %d小时 %d分", days, hours, mins)
	}
	return fmt.Sprintf("%d小时 %d分", hours, mins)
}

func readMemSummary() string {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return "未知"
	}
	var totalKB, availKB int64
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseInt(f[1], 10, 64)
		switch f[0] {
		case "MemTotal:":
			totalKB = v
		case "MemAvailable:":
			availKB = v
		}
	}
	if totalKB <= 0 {
		return "未知"
	}
	usedGB := float64(totalKB-availKB) / 1024.0 / 1024.0
	totalGB := float64(totalKB) / 1024.0 / 1024.0
	return fmt.Sprintf("%.1f / %.1f GB", usedGB, totalGB)
}

func readLoadAvg() string {
	f := strings.Fields(readStrFile("/proc/loadavg"))
	if len(f) >= 3 {
		return fmt.Sprintf("%s %s %s", f[0], f[1], f[2])
	}
	return "未知"
}

func readActiveWAN(ctx context.Context) (iface string, ipv6 string) {
	rules := cmdOut(ctx, 2*time.Second, "/system/bin/ip", "-6", "rule", "show")
	for _, line := range strings.Split(rules, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "31000:") {
			fields := strings.Fields(line)
			for i := 0; i < len(fields)-1; i++ {
				if fields[i] == "lookup" {
					iface = fields[i+1]
					break
				}
			}
			break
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
	if _, err := os.Stat("/data/adb/modules/ddnsgo/get_wan_ipv6.sh"); err == nil {
		ipv6 = cmdOut(ctx, 3*time.Second, "/system/bin/sh", "/data/adb/modules/ddnsgo/get_wan_ipv6.sh")
	}
	if ipv6 == "" && iface != "" {
		out := cmdOut(ctx, 2*time.Second, "/system/bin/ip", "-6", "-o", "addr", "show", "dev", iface, "scope", "global")
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "deprecated") || strings.Contains(line, "tentative") {
				continue
			}
			fields := strings.Fields(line)
			for i := 0; i < len(fields)-1; i++ {
				if fields[i] == "inet6" {
					addr := strings.SplitN(fields[i+1], "/", 2)[0]
					if !strings.HasPrefix(addr, "fe80:") && !strings.HasPrefix(addr, "fc") && !strings.HasPrefix(addr, "fd") {
						ipv6 = addr
						if !strings.Contains(line, "temporary") {
							return iface, ipv6
						}
					}
				}
			}
		}
	}
	return iface, ipv6
}

func readHotspotAndEth(ctx context.Context) (ethStatus string, hotspotCount int) {
	ethLink := cmdOut(ctx, 2*time.Second, "/system/bin/ip", "-4", "-o", "addr", "show", "dev", "eth0")
	if ethLink != "" {
		fields := strings.Fields(ethLink)
		ip4 := ""
		for i := 0; i < len(fields)-1; i++ {
			if fields[i] == "inet" {
				ip4 = fields[i+1]
				break
			}
		}
		if ip4 != "" {
			ethStatus = strings.SplitN(ip4, "/", 2)[0]
		} else {
			ethStatus = "已连无IP"
		}
	} else {
		rawLink := cmdOut(ctx, 2*time.Second, "/system/bin/ip", "link", "show", "dev", "eth0")
		if rawLink == "" {
			ethStatus = "未插网口"
		} else if strings.Contains(rawLink, "NO-CARRIER") {
			ethStatus = "未插网线"
		} else {
			ethStatus = "未共享"
		}
	}

	neigh := cmdOut(ctx, 2*time.Second, "/system/bin/ip", "-4", "neigh", "show", "dev", "wlan2")
	for _, line := range strings.Split(neigh, "\n") {
		if strings.Contains(line, "REACHABLE") || strings.Contains(line, "STALE") || strings.Contains(line, "DELAY") {
			hotspotCount++
		}
	}
	return ethStatus, hotspotCount
}

func readADBStatus(ctx context.Context) string {
	port := cmdOut(ctx, 2*time.Second, "/system/bin/getprop", "service.adb.tcp.port")
	pid := cmdOut(ctx, 2*time.Second, "/system/bin/pidof", "adbd")
	if pid == "" {
		return "⚪ 未运行"
	}
	if port != "" && port != "-1" {
		return fmt.Sprintf("🟢 TCP :%s（公网已隔离）", port)
	}
	return "🟡 仅 USB"
}

func readADBBadge(ctx context.Context) string {
	port := cmdOut(ctx, 2*time.Second, "/system/bin/getprop", "service.adb.tcp.port")
	pid := cmdOut(ctx, 2*time.Second, "/system/bin/pidof", "adbd")
	if pid == "" {
		return "⚪ ADB"
	}
	if port != "" && port != "-1" {
		return fmt.Sprintf("🟢 ADB:%s", port)
	}
	return "🟡 ADB:USB"
}

func readProcBadge(label, pidFile, fallbackName string) string {
	pid := ""
	if pidFile != "" {
		p := readStrFile(pidFile)
		if p != "" {
			if _, err := os.Stat("/proc/" + p); err == nil {
				pid = p
			}
		}
	}
	if pid == "" && fallbackName != "" {
		out := cmdOut(context.Background(), 2*time.Second, "/system/bin/pidof", fallbackName)
		fields := strings.Fields(out)
		if len(fields) > 0 {
			pid = fields[0]
		}
	}
	if pid == "" {
		return "🔴 " + label
	}
	return "🟢 " + label
}

func readProcSummary(pidFile, fallbackName string) string {
	pid := ""
	if pidFile != "" {
		p := readStrFile(pidFile)
		if p != "" {
			if _, err := os.Stat("/proc/" + p); err == nil {
				pid = p
			}
		}
	}
	if pid == "" && fallbackName != "" {
		out := cmdOut(context.Background(), 2*time.Second, "/system/bin/pidof", fallbackName)
		fields := strings.Fields(out)
		if len(fields) > 0 {
			pid = fields[0]
		}
	}
	if pid == "" {
		return "⚪ 未运行"
	}
	rss := ""
	if raw, err := os.ReadFile("/proc/" + pid + "/status"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				f := strings.Fields(line)
				if len(f) >= 2 {
					kb, _ := strconv.ParseInt(f[1], 10, 64)
					rss = fmt.Sprintf("%.1fMB", float64(kb)/1024.0)
				}
				break
			}
		}
	}
	if rss != "" {
		return fmt.Sprintf("🟢 运行中 (PID %s, %s)", pid, rss)
	}
	return fmt.Sprintf("🟢 运行中 (PID %s)", pid)
}

func BuildPowerHTML(ctx context.Context, cfg Config, bypassMode string) string {
	p := ReadPowerSnapshotWithNode(cfg.BypassNode)
	th := ReadThermalSnapshot()
	var b strings.Builder
	fmt.Fprintf(&b, "🔋 <b>%s · 供电与旁路</b>\n\n", esc(cfg.DeviceName))
	if !p.Available {
		b.WriteString("<blockquote>未检测到电源节点</blockquote>")
		return b.String()
	}
	b.WriteString("<blockquote>")
	fmt.Fprintf(&b, "<b>%s</b> · <b>%d%%</b>（%s）\n", esc(p.ModeLabel()), p.Capacity, esc(translateBatteryStatus(p.BatteryStatus)))
	if p.BypassNodeVal != "" {
		fmt.Fprintf(&b, "策略：%s", esc(p.PolicyLabel(bypassMode, cfg.BypassDisablePct, cfg.BypassEnablePct)))
	}
	b.WriteString("</blockquote>\n\n")

	b.WriteString("<blockquote><b>电气与温控</b>\n")
	if p.USBOnline {
		proto := p.USBRealType
		if proto == "" {
			proto = "USB"
		}
		fmt.Fprintf(&b, "外接：<code>%s</code> · <code>%s</code>\n", esc(proto), esc(p.FormatInputCompact()))
	} else {
		b.WriteString("外接：未连接（消耗电池中）\n")
	}
	fmt.Fprintf(&b, "电池：<code>%d mA</code> · <code>%.2fV</code>\n", p.BatteryCurrMA, p.BatteryVoltageV)
	fmt.Fprintf(&b, "温度：%s", th.FormatLine())
	b.WriteString("</blockquote>")
	return b.String()
}

func BuildStatusHTML(ctx context.Context, cfg Config, bypassMode string, netRate NetRateSnapshot) string {
	power := ReadPowerSnapshotWithNode(cfg.BypassNode)
	th := ReadThermalSnapshot()
	radio := ReadRadioSnapshot(ctx)
	ethStatus, hsCnt := readHotspotAndEth(ctx)

	bbrCC := strings.ToUpper(readStrFile("/proc/sys/net/ipv4/tcp_congestion_control"))
	if bbrCC == "" {
		bbrCC = "?"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "📊 <b>%s · 运行总览</b>\n\n", esc(cfg.DeviceName))

	// Block 1: Power & Thermal (compact, zero duplicate fields)
	b.WriteString("<blockquote><b>供电与温控</b>\n")
	if power.Available {
		fmt.Fprintf(&b, "%s · <b>%d%%</b>（%s）\n",
			esc(power.ModeLabel()), power.Capacity, esc(power.PolicyCompact(bypassMode, cfg.BypassDisablePct, cfg.BypassEnablePct)))
		if power.USBOnline {
			fmt.Fprintf(&b, "功率：<code>%s</code> · 电池 <code>%d mA</code>\n", esc(power.FormatInputCompact()), power.BatteryCurrMA)
		} else {
			fmt.Fprintf(&b, "电池放电：<code>%d mA</code> · <code>%.2fV</code>\n", power.BatteryCurrMA, power.BatteryVoltageV)
		}
	} else {
		b.WriteString("电源状态：未知\n")
	}
	fmt.Fprintf(&b, "温度：%s", th.FormatCompactLine())
	b.WriteString("</blockquote>\n\n")

	// Block 2: Cellular & Network
	b.WriteString("<blockquote><b>网络与信号</b>\n")
	fmt.Fprintf(&b, "%s\n", esc(radio.FormatCompactLine()))
	if netRate.Iface != "" {
		totalBytes := netRate.RxTotal + netRate.TxTotal
		fmt.Fprintf(&b, "网速：↓ <code>%s</code> · ↑ <code>%s</code>（累计 <code>%s</code>）\n",
			esc(formatSpeed(netRate.RxBps)), esc(formatSpeed(netRate.TxBps)), esc(formatBytes(totalBytes)))
	}
	fmt.Fprintf(&b, "热点 <b>%d 台</b> · 网口 %s · <code>%s</code>", hsCnt, esc(ethStatus), esc(bbrCC))
	b.WriteString("</blockquote>\n\n")

	// Block 3: Services & System
	nasBadge := "⚪ LanNAS"
	if findLanNASCtl() != "" {
		nasBadge = readProcBadge("LanNAS", "/data/adb/lannas/lannas.pid", "lannas")
	}
	b.WriteString("<blockquote><b>后台服务</b>\n")
	fmt.Fprintf(&b, "%s · %s · %s · %s\n",
		readProcBadge("Proxy", "/data/adb/coreproxy/run/mihomo.pid", "mihomo"),
		readProcBadge("DDNS", "", "ddns-go"),
		nasBadge,
		readADBBadge(ctx))
	fmt.Fprintf(&b, "运行 %s · 内存 <code>%s</code>", esc(readUptime()), esc(readMemSummary()))
	b.WriteString("</blockquote>")
	return b.String()
}

func BuildNetHTML(ctx context.Context, deviceName string, netRate NetRateSnapshot) string {
	wanIface, wanIPv6 := readActiveWAN(ctx)
	ethStatus, _ := readHotspotAndEth(ctx)
	clients := ReadConnectedClients(ctx)
	coreStatus := readProcSummary("/data/adb/coreproxy/run/mihomo.pid", "mihomo")
	ddnsStatus := readProcSummary("", "ddns-go")
	bbrCC := strings.ToUpper(readStrFile("/proc/sys/net/ipv4/tcp_congestion_control"))
	if bbrCC == "" {
		bbrCC = "?"
	}
	if wanIface == "" {
		wanIface = "未知"
	}
	if wanIPv6 == "" {
		wanIPv6 = "无"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "🌐 <b>%s · 网络与设备</b>\n\n", esc(deviceName))

	b.WriteString("<blockquote><b>公网与流量</b>\n")
	fmt.Fprintf(&b, "出口：<code>%s</code> · <code>%s</code>\n", esc(wanIface), esc(bbrCC))
	fmt.Fprintf(&b, "IPv6：<code>%s</code>\n", esc(wanIPv6))
	if netRate.Iface != "" {
		fmt.Fprintf(&b, "实时：<b>↓ %s</b> · <b>↑ %s</b>\n", esc(formatSpeed(netRate.RxBps)), esc(formatSpeed(netRate.TxBps)))
		fmt.Fprintf(&b, "累计：↓ <code>%s</code> · ↑ <code>%s</code>\n", esc(formatBytes(netRate.RxTotal)), esc(formatBytes(netRate.TxTotal)))
	}
	fmt.Fprintf(&b, "网口：%s", esc(ethStatus))
	b.WriteString("</blockquote>\n\n")

	b.WriteString("<blockquote><b>网络服务</b>\n")
	fmt.Fprintf(&b, "CoreProxy：%s\n", coreStatus)
	fmt.Fprintf(&b, "DDNS-Go：%s", ddnsStatus)
	b.WriteString("</blockquote>\n\n")

	fmt.Fprintf(&b, "<blockquote><b>在线设备（%d 台）</b>\n", len(clients))
	if len(clients) == 0 {
		b.WriteString("暂无活跃接入设备")
	} else {
		for i, c := range clients {
			if i > 0 {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "• %s <code>%s</code> · <code>%s</code>", esc(c.Kind), esc(c.IP), esc(c.MAC))
		}
	}
	b.WriteString("</blockquote>")
	return b.String()
}

func BuildToolsHTML(ctx context.Context, cfg Config, prefRadio string) string {
	nasStatus := GetLanNASStatus()
	adbStatus := readADBStatus(ctx)
	wgStr := "已开启"
	if !cfg.WirelessGuard {
		wgStr = "已关闭"
	}
	scrStr := "已关闭"
	if cfg.AutoScreenOffSec > 0 {
		scrStr = fmt.Sprintf("%d 分钟自动熄屏", cfg.AutoScreenOffSec/60)
	}
	bypassStr := "已关闭"
	if cfg.AutoBypass {
		bypassStr = fmt.Sprintf("自动 %d%%-%d%%", cfg.BypassDisablePct, cfg.BypassEnablePct)
	}
	radioPrefStr := "跟随系统"
	switch NormalizeRadioMode(prefRadio) {
	case "4g":
		radioPrefStr = "仅 4G（重启保持）"
	case "5g4g":
		radioPrefStr = "5G+4G 自动（重启保持）"
	case "5g":
		radioPrefStr = "仅 5G SA（重启保持）"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "🧰 <b>%s · 工具与守护</b>\n\n", esc(cfg.DeviceName))
	b.WriteString("<blockquote><b>本机服务</b>\n")
	fmt.Fprintf(&b, "LanNAS：%s\n", nasStatus)
	if findLanNASCtl() != "" {
		b.WriteString("网盘入口：<code>http://8t.local:1112</code>\n")
	}
	fmt.Fprintf(&b, "无线 ADB：%s", adbStatus)
	b.WriteString("</blockquote>\n\n")

	b.WriteString("<blockquote><b>无人值守策略</b>\n")
	fmt.Fprintf(&b, "无线自愈：%s · 熄屏：%s\n", esc(wgStr), esc(scrStr))
	fmt.Fprintf(&b, "旁路护电：%s\n", esc(bypassStr))
	fmt.Fprintf(&b, "射频锁定：%s", esc(radioPrefStr))
	b.WriteString("</blockquote>")
	return b.String()
}
