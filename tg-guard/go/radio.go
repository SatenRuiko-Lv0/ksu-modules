package main

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const unavailableRF = 2147483647

type RadioSnapshot struct {
	Available    bool
	Operator     string
	RAT          string
	IsNR         bool
	IsCA         bool
	Band         string
	BandwidthMHz int
	PCI          int
	ARFCN        int
	CellID       string
	TAC          string
	AllowedMode  string

	RSRP  int
	RSRQ  int
	SINR  int
	RSSI  int
	Level int
}

var (
	reIntKV    = regexp.MustCompile(`\b([a-zA-Z0-9_]+)\s*=\s*(-?\d+)`)
	reBands    = regexp.MustCompile(`mBands\s*=\s*\[([^\]]*)\]`)
	reBwList   = regexp.MustCompile(`mCellBandwidths=\[(\d+)`)
	reOpAlpha  = regexp.MustCompile(`mOperatorAlphaLong=([^,}]+)`)
	reDataTech = regexp.MustCompile(`getRilDataRadioTechnology=\d+\(([^)]+)\)`)
)

// parseIntMap extracts all key=int pairs in a single zero-recompilation pass.
func parseIntMap(s string) map[string]int {
	m := make(map[string]int, 16)
	for _, sub := range reIntKV.FindAllStringSubmatch(s, -1) {
		if len(sub) < 3 {
			continue
		}
		if _, exists := m[sub[1]]; exists {
			continue
		}
		if v, err := strconv.Atoi(sub[2]); err == nil {
			m[sub[1]] = v
		}
	}
	return m
}

func getIntOr(m map[string]int, key string) int {
	if v, ok := m[key]; ok {
		return v
	}
	return unavailableRF
}

func isValidRF(v int) bool {
	return v != unavailableRF && v != -32768 && v > -200 && v < 200
}

func parseSignalStrengthLine(line string) (isNR bool, rsrp, rsrq, sinr, rssi, level int, ok bool) {
	rsrp, rsrq, sinr, rssi = unavailableRF, unavailableRF, unavailableRF, unavailableRF
	lteIdx := strings.Index(line, "mLte=CellSignalStrengthLte:")
	nrIdx := strings.Index(line, "mNr=CellSignalStrengthNr:")
	primaryNR := strings.Contains(line, "primary=CellSignalStrengthNr")

	var ltePart, nrPart string
	if lteIdx >= 0 {
		end := len(line)
		if nrIdx > lteIdx {
			end = nrIdx
		}
		ltePart = line[lteIdx:end]
	}
	if nrIdx >= 0 {
		nrPart = line[nrIdx:]
	}

	if primaryNR && nrPart != "" {
		kv := parseIntMap(nrPart)
		rsrp = getIntOr(kv, "ssRsrp")
		if !isValidRF(rsrp) {
			rsrp = getIntOr(kv, "csiRsrp")
		}
		rsrq = getIntOr(kv, "ssRsrq")
		if !isValidRF(rsrq) {
			rsrq = getIntOr(kv, "csiRsrq")
		}
		sinr = getIntOr(kv, "ssSinr")
		if !isValidRF(sinr) {
			sinr = getIntOr(kv, "csiSinr")
		}
		if lvl := getIntOr(kv, "level"); lvl >= 0 && lvl <= 5 {
			level = lvl
		}
		if isValidRF(rsrp) || isValidRF(rsrq) || isValidRF(sinr) {
			return true, rsrp, rsrq, sinr, unavailableRF, level, true
		}
	}

	if ltePart != "" {
		kv := parseIntMap(ltePart)
		rsrp = getIntOr(kv, "rsrp")
		rsrq = getIntOr(kv, "rsrq")
		sinr = getIntOr(kv, "rssnr")
		rssi = getIntOr(kv, "rssi")
		if lvl := getIntOr(kv, "level"); lvl >= 0 && lvl <= 5 {
			level = lvl
		}
		if isValidRF(rsrp) || isValidRF(rsrq) || isValidRF(sinr) {
			return false, rsrp, rsrq, sinr, rssi, level, true
		}
	}

	if nrPart != "" {
		kv := parseIntMap(nrPart)
		rsrp = getIntOr(kv, "ssRsrp")
		rsrq = getIntOr(kv, "ssRsrq")
		sinr = getIntOr(kv, "ssSinr")
		if lvl := getIntOr(kv, "level"); lvl >= 0 && lvl <= 5 {
			level = lvl
		}
		if isValidRF(rsrp) || isValidRF(rsrq) || isValidRF(sinr) {
			return true, rsrp, rsrq, sinr, unavailableRF, level, true
		}
	}
	return false, unavailableRF, unavailableRF, unavailableRF, unavailableRF, 0, false
}

func ReadRadioSnapshot(ctx context.Context) RadioSnapshot {
	snap := RadioSnapshot{
		RSRP:  unavailableRF,
		RSRQ:  unavailableRF,
		SINR:  unavailableRF,
		RSSI:  unavailableRF,
		PCI:   unavailableRF,
		ARFCN: unavailableRF,
	}

	snap.AllowedMode = cmdOut(ctx, 2*time.Second, "/system/bin/cmd", "phone", "get-allowed-network-types-for-users", "-s", "0")

	regOut := cmdOut(ctx, 3*time.Second, "/system/bin/sh", "-c",
		`dumpsys telephony.registry | awk '/^  Phone Id=0/{p=1} /^  Phone Id=1/{p=0} p' | grep -E "mServiceState=|mCellInfo=|mPhysicalChannelConfigs=" | head -n 6`)
	for _, line := range strings.Split(regOut, "\n") {
		if strings.Contains(line, "mServiceState=") {
			snap.Available = true
			if m := reOpAlpha.FindStringSubmatch(line); len(m) >= 2 {
				snap.Operator = strings.TrimSpace(m[1])
			}
			if m := reDataTech.FindStringSubmatch(line); len(m) >= 2 {
				snap.RAT = strings.TrimSpace(m[1])
			}
			if strings.Contains(line, "isUsingCarrierAggregation=true") {
				snap.IsCA = true
			}
			if m := reBwList.FindStringSubmatch(line); len(m) >= 2 {
				if khz, err := strconv.Atoi(m[1]); err == nil && khz > 0 {
					snap.BandwidthMHz = khz / 1000
				}
			}
			if strings.Contains(line, "CellIdentityNr:{") {
				snap.IsNR = true
				sub := line[strings.Index(line, "CellIdentityNr:{"):]
				kv := parseIntMap(sub)
				if m := reBands.FindStringSubmatch(sub); len(m) >= 2 && strings.TrimSpace(m[1]) != "" {
					snap.Band = "N" + strings.TrimSpace(m[1])
				}
				snap.PCI = getIntOr(kv, "mPci")
				snap.ARFCN = getIntOr(kv, "mNrArfcn")
				if tac := getIntOr(kv, "mTac"); tac != unavailableRF {
					snap.TAC = strconv.Itoa(tac)
				}
				if nci := getIntOr(kv, "mNci"); nci != unavailableRF {
					snap.CellID = strconv.Itoa(nci)
				}
			} else if strings.Contains(line, "CellIdentityLte:{") {
				sub := line[strings.Index(line, "CellIdentityLte:{"):]
				kv := parseIntMap(sub)
				if m := reBands.FindStringSubmatch(sub); len(m) >= 2 && strings.TrimSpace(m[1]) != "" {
					snap.Band = "B" + strings.TrimSpace(m[1])
				}
				if bw := getIntOr(kv, "mBandwidth"); bw > 0 && bw != unavailableRF && snap.BandwidthMHz == 0 {
					snap.BandwidthMHz = bw / 1000
				}
				snap.PCI = getIntOr(kv, "mPci")
				snap.ARFCN = getIntOr(kv, "mEarfcn")
				if tac := getIntOr(kv, "mTac"); tac != unavailableRF {
					snap.TAC = strconv.Itoa(tac)
				}
				if ci := getIntOr(kv, "mCi"); ci != unavailableRF {
					snap.CellID = strconv.Itoa(ci)
				}
			}
		} else if strings.Contains(line, "mPhysicalChannelConfigs=") && snap.BandwidthMHz == 0 {
			kv := parseIntMap(line)
			if bw := getIntOr(kv, "mCellBandwidthDownlinkKhz"); bw > 0 && bw != unavailableRF {
				snap.BandwidthMHz = bw / 1000
			}
		}
	}

	sigLine := cmdOut(ctx, 3*time.Second, "/system/bin/sh", "-c",
		`dumpsys activity service TelephonyDebugService 2>/dev/null | awk '/SignalStrengthController - phoneId: 0/{p=1} /AccessNetworksManager-0:/{p=0} p && /mSignalStrength=SignalStrength:/' | tail -n 1`)
	if sigLine != "" {
		if isNR, rsrp, rsrq, sinr, rssi, lvl, ok := parseSignalStrengthLine(sigLine); ok {
			snap.Available = true
			if snap.RAT == "" {
				snap.IsNR = isNR
			}
			snap.RSRP = rsrp
			snap.RSRQ = rsrq
			snap.SINR = sinr
			snap.RSSI = rssi
			snap.Level = lvl
		}
	}

	if !isValidRF(snap.RSRP) && strings.Contains(regOut, "mCellInfo=") {
		for _, line := range strings.Split(regOut, "\n") {
			if !strings.Contains(line, "mCellInfo=") {
				continue
			}
			if idx := strings.Index(line, "mRegistered=YES"); idx >= 0 {
				sub := line[idx:]
				if end := strings.Index(sub, "mRegistered=NO"); end > 0 {
					sub = sub[:end]
				}
				kv := parseIntMap(sub)
				if strings.Contains(sub, "CellSignalStrengthNr") {
					snap.RSRP = getIntOr(kv, "ssRsrp")
					snap.RSRQ = getIntOr(kv, "ssRsrq")
					snap.SINR = getIntOr(kv, "ssSinr")
					if lvl := getIntOr(kv, "level"); lvl >= 0 && lvl <= 5 {
						snap.Level = lvl
					}
				} else if strings.Contains(sub, "CellSignalStrengthLte") {
					snap.RSRP = getIntOr(kv, "rsrp")
					snap.RSRQ = getIntOr(kv, "rsrq")
					snap.SINR = getIntOr(kv, "rssnr")
					snap.RSSI = getIntOr(kv, "rssi")
					if lvl := getIntOr(kv, "level"); lvl >= 0 && lvl <= 5 {
						snap.Level = lvl
					}
				}
			}
		}
	}

	return snap
}

func NormalizeRadioMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "4g", "5g4g", "5g":
		return strings.ToLower(strings.TrimSpace(mode))
	default:
		return ""
	}
}

func ClassifyAllowedMode(raw string) string {
	m := strings.ToUpper(strings.TrimSpace(raw))
	if m == "" || strings.Contains(m, "NO VALID") || strings.Contains(m, "NOT A VALID") || strings.Contains(m, "ERROR") {
		return ""
	}
	hasNR := strings.Contains(m, "NR")
	hasLTE := strings.Contains(m, "LTE")
	switch {
	case hasNR && !hasLTE:
		return "5g"
	case hasNR && hasLTE:
		return "5g4g"
	case !hasNR && hasLTE:
		return "4g"
	default:
		return ""
	}
}

func ReadCurrentAllowedMode(ctx context.Context) string {
	raw := cmdOut(ctx, 3*time.Second, "/system/bin/cmd", "phone", "get-allowed-network-types-for-users", "-s", "0")
	return ClassifyAllowedMode(raw)
}

func EnsurePreferredNetworkMode(ctx context.Context, preferred string) (bool, string) {
	want := NormalizeRadioMode(preferred)
	if want == "" {
		return false, ""
	}
	cur := ReadCurrentAllowedMode(ctx)
	if cur == "" {
		return false, ""
	}
	if cur == want {
		return false, ""
	}
	label, err := SetNetworkMode(ctx, want)
	if err != nil {
		logf("WARN", "failed to restore preferred SIM0 network mode %s: %v", want, err)
		return false, ""
	}
	logf("INFO", "restored preferred SIM0 network mode: %s (was %s)", label, cur)
	return true, label
}

func (r RadioSnapshot) AllowedModeLabel() string {
	m := strings.ToUpper(strings.TrimSpace(r.AllowedMode))
	switch {
	case m == "":
		return "未知"
	case m == "NR":
		return "仅 5G SA"
	case strings.Contains(m, "NR") && strings.Contains(m, "LTE"):
		return "5G + 4G 自动"
	case !strings.Contains(m, "NR") && strings.Contains(m, "LTE"):
		return "仅 4G (LTE/4G+)"
	default:
		return m
	}
}

func (r RadioSnapshot) RATLabel() string {
	rat := strings.ToUpper(r.RAT)
	switch {
	case strings.Contains(rat, "NR_SA") || rat == "NR":
		return "5G SA"
	case strings.Contains(rat, "NR"):
		return "5G " + rat
	case rat == "LTE_CA" || (rat == "LTE" && r.IsCA):
		return "4G+ (LTE_CA)"
	case rat == "LTE":
		return "4G (LTE)"
	case rat == "":
		return "未知"
	default:
		return rat
	}
}

func rsrpGrade(v int) string {
	if !isValidRF(v) {
		return ""
	}
	switch {
	case v >= -80:
		return "极强"
	case v >= -90:
		return "良好"
	case v >= -100:
		return "一般"
	case v >= -110:
		return "较弱"
	default:
		return "极弱"
	}
}

func sinrGrade(v int) string {
	if !isValidRF(v) {
		return ""
	}
	switch {
	case v >= 20:
		return "极佳"
	case v >= 13:
		return "良好"
	case v >= 3:
		return "一般"
	default:
		return "干扰重"
	}
}

func fmtRF(v int, unit string) string {
	if !isValidRF(v) {
		return "N/A"
	}
	return fmt.Sprintf("%d %s", v, unit)
}

func shortOperator(op string) string {
	op = strings.TrimSpace(op)
	switch {
	case strings.Contains(op, "联通"):
		return "联通"
	case strings.Contains(op, "移动"):
		return "移动"
	case strings.Contains(op, "电信"):
		return "电信"
	case strings.Contains(op, "广电"):
		return "广电"
	default:
		return op
	}
}

func (r RadioSnapshot) FormatCompactLine() string {
	if !r.Available {
		return "无蜂窝信号"
	}
	op := shortOperator(r.Operator)
	rat := r.RATLabel()
	if rat == "4G (LTE)" {
		rat = "4G"
	} else if rat == "4G+ (LTE_CA)" {
		rat = "4G+"
	}
	band := r.Band
	if band != "" && r.BandwidthMHz > 0 {
		band = fmt.Sprintf("%s (%dMHz)", band, r.BandwidthMHz)
	}
	head := rat
	if op != "" {
		head = op + " " + head
	}
	if band != "" {
		head += " · " + band
	}
	rg := rsrpGrade(r.RSRP)
	rsrpStr := fmtRF(r.RSRP, "dBm")
	if rg != "" {
		rsrpStr += " " + rg
	}
	if isValidRF(r.SINR) {
		return fmt.Sprintf("%s · %s · SINR %s", head, rsrpStr, fmtRF(r.SINR, "dB"))
	}
	return fmt.Sprintf("%s · %s", head, rsrpStr)
}

func (r RadioSnapshot) ActiveModeCode() string {
	return ClassifyAllowedMode(r.AllowedMode)
}

func (r RadioSnapshot) FormatDetail(deviceName string) string {
	return r.FormatDetailWithPref(deviceName, "")
}

func (r RadioSnapshot) FormatDetailWithPref(deviceName, prefMode string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "📶 <b>%s · 蜂窝信号</b>\n\n", esc(deviceName))
	if !r.Available {
		b.WriteString("<blockquote>未读取到蜂窝状态，请确认 SIM 卡在位。</blockquote>")
		return b.String()
	}
	op := r.Operator
	if op == "" {
		op = "未知运营商"
	}
	bandInfo := r.Band
	if bandInfo != "" && r.BandwidthMHz > 0 {
		bandInfo += fmt.Sprintf(" (%d MHz)", r.BandwidthMHz)
	}
	b.WriteString("<blockquote>")
	fmt.Fprintf(&b, "%s · <b>%s</b>", esc(op), esc(r.RATLabel()))
	if bandInfo != "" {
		fmt.Fprintf(&b, " · %s", esc(bandInfo))
	}
	b.WriteByte('\n')
	policy := r.AllowedModeLabel()
	if NormalizeRadioMode(prefMode) != "" {
		policy += "（重启自动保持）"
	}
	fmt.Fprintf(&b, "策略：<b>%s</b>", esc(policy))
	b.WriteString("</blockquote>\n\n")

	rg := rsrpGrade(r.RSRP)
	rsrpNote := ""
	if rg != "" && r.Level > 0 {
		rsrpNote = fmt.Sprintf("（%s · %d/4 格）", rg, r.Level)
	} else if rg != "" {
		rsrpNote = "（" + rg + "）"
	} else if r.Level > 0 {
		rsrpNote = fmt.Sprintf("（%d/4 格）", r.Level)
	}
	sg := sinrGrade(r.SINR)
	if sg != "" {
		sg = "（" + sg + "）"
	}
	b.WriteString("<blockquote><b>信号指标</b>\n")
	fmt.Fprintf(&b, "强度 RSRP：<b>%s</b>%s\n", esc(fmtRF(r.RSRP, "dBm")), esc(rsrpNote))
	fmt.Fprintf(&b, "质量 RSRQ：<b>%s</b>\n", esc(fmtRF(r.RSRQ, "dB")))
	fmt.Fprintf(&b, "信噪 SINR：<b>%s</b>%s", esc(fmtRF(r.SINR, "dB")), esc(sg))
	b.WriteString("</blockquote>")

	var meta []string
	if r.PCI != unavailableRF {
		meta = append(meta, fmt.Sprintf("PCI %d", r.PCI))
	}
	if r.ARFCN != unavailableRF {
		meta = append(meta, fmt.Sprintf("ARFCN %d", r.ARFCN))
	}
	if isValidRF(r.RSSI) {
		meta = append(meta, fmt.Sprintf("RSSI %d dBm", r.RSSI))
	}
	if len(meta) > 0 {
		fmt.Fprintf(&b, "\n<i>小区：%s</i>", esc(strings.Join(meta, " · ")))
	}
	return b.String()
}

func SetNetworkMode(ctx context.Context, mode string) (string, error) {
	var mask, label string
	switch mode {
	case "4g":
		mask = "01000001000000000000"
		label = "仅 4G (LTE/4G+)"
	case "5g4g":
		mask = "11000001000000000000"
		label = "5G + 4G 自动"
	case "5g":
		mask = "10000000000000000000"
		label = "仅 5G SA"
	default:
		return "", fmt.Errorf("unknown network mode %q", mode)
	}
	out := cmdOut(ctx, 5*time.Second, "/system/bin/cmd", "phone", "set-allowed-network-types-for-users", "-s", "0", mask)
	if strings.Contains(strings.ToLower(out), "error") || strings.Contains(strings.ToLower(out), "invalid") {
		return "", fmt.Errorf("cmd phone failed: %s", out)
	}
	logf("INFO", "switched SIM0 network mode to %s (mask=%s)", label, mask)
	return label, nil
}

func RedialMobileData(ctx context.Context) error {
	logf("INFO", "redialing mobile data (svc data disable -> enable)")
	_ = cmdOut(ctx, 4*time.Second, "/system/bin/svc", "data", "disable")
	select {
	case <-ctx.Done():
		_ = cmdOut(context.Background(), 4*time.Second, "/system/bin/svc", "data", "enable")
		return ctx.Err()
	case <-time.After(2 * time.Second):
	}
	_ = cmdOut(ctx, 4*time.Second, "/system/bin/svc", "data", "enable")
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(4 * time.Second):
	}
	return nil
}
