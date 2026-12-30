package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	BotToken            string
	ChatID              int64
	ThreadID            int64
	AllowedUserIDs      []int64
	DeviceName          string
	APIBase             string
	APIBaseFallback     string
	SMSForward          bool
	SMSSend             bool
	PowerMonitor        bool
	PDDropAlert         bool
	PowerLostAlert      bool
	PowerDebounceSec    int
	TempAlertC          float64
	CPUTempAlertC       float64
	LowBatteryAlertPct  int
	HighBatteryAlertPct int
	BootNotify          bool
	RebootConfirmSec    int

	// v2.0 Unattended automation (replaces ShortX + Nightmare Remote)
	AutoBypass           bool
	BypassEnablePct      int
	BypassDisablePct     int
	BypassNode           string
	WirelessGuard        bool
	GuardKeepWifi        bool
	GuardKeepData        bool
	GuardKeepHotspot     bool
	GuardKeepLocation    bool
	GuardDisableBT       bool
	GuardDisableNFC      bool
	GuardDisableAirplane bool
	AutoScreenOffSec     int
	AutoADBTCPPort       int
	KeepFloatService     string

	// v2.0 Location & optional anti-theft fence (default disabled per user preference)
	LocationAlertEnabled bool
	LocationAlertMeters  float64
}

func DefaultConfig() Config {
	return Config{
		DeviceName:          "OnePlus 8T",
		APIBase:             "https://api.telegram.org",
		APIBaseFallback:     "",
		SMSForward:          true,
		SMSSend:             true,
		PowerMonitor:        true,
		PDDropAlert:         true,
		PowerLostAlert:      true,
		PowerDebounceSec:    8,
		TempAlertC:          45.0,
		CPUTempAlertC:       80.0,
		LowBatteryAlertPct:  30,
		HighBatteryAlertPct: 92,
		BootNotify:          true,
		RebootConfirmSec:    30,

		AutoBypass:           true,
		BypassEnablePct:      80,
		BypassDisablePct:     40,
		BypassNode:           "/sys/devices/virtual/oplus_chg/battery/mmi_charging_enable",
		WirelessGuard:        true,
		GuardKeepWifi:        true,
		GuardKeepData:        true,
		GuardKeepHotspot:     true,
		GuardKeepLocation:    true,
		GuardDisableBT:       true,
		GuardDisableNFC:      true,
		GuardDisableAirplane: true,
		AutoScreenOffSec:     600,
		AutoADBTCPPort:       5555,
		KeepFloatService:     "com.byyoung.setting/.Setting.Monitor.Personal.FloatService",

		LocationAlertEnabled: false,
		LocationAlertMeters:  500,
	}
}

func stripYAMLComment(val string) string {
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

func parseInt64List(raw string) []int64 {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "[")
	raw = strings.TrimSuffix(raw, "]")
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	var out []int64
	for _, p := range parts {
		p = strings.TrimSpace(strings.Trim(p, `"'`))
		if p == "" {
			continue
		}
		if v, err := strconv.ParseInt(p, 10, 64); err == nil && v != 0 {
			out = append(out, v)
		}
	}
	return out
}

func parseBoolVal(val string) bool {
	return strings.EqualFold(val, "true") || val == "1" || strings.EqualFold(val, "yes")
}

func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	f, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		val := stripYAMLComment(line[colon+1:])

		switch key {
		case "bot_token":
			cfg.BotToken = val
		case "chat_id":
			if val != "" {
				v, err := strconv.ParseInt(val, 10, 64)
				if err != nil {
					return cfg, fmt.Errorf("line %d: invalid chat_id %q", lineNo, val)
				}
				cfg.ChatID = v
			}
		case "thread_id":
			if val != "" {
				v, err := strconv.ParseInt(val, 10, 64)
				if err != nil {
					return cfg, fmt.Errorf("line %d: invalid thread_id %q", lineNo, val)
				}
				cfg.ThreadID = v
			}
		case "allowed_user_ids":
			cfg.AllowedUserIDs = parseInt64List(val)
		case "device_name":
			if val != "" {
				cfg.DeviceName = val
			}
		case "api_base":
			if val != "" {
				cfg.APIBase = strings.TrimRight(val, "/")
			}
		case "api_base_fallback":
			cfg.APIBaseFallback = strings.TrimRight(val, "/")
		case "sms_forward":
			cfg.SMSForward = parseBoolVal(val)
		case "sms_send":
			cfg.SMSSend = parseBoolVal(val)
		case "power_monitor":
			cfg.PowerMonitor = parseBoolVal(val)
		case "pd_drop_alert":
			cfg.PDDropAlert = parseBoolVal(val)
		case "power_lost_alert":
			cfg.PowerLostAlert = parseBoolVal(val)
		case "power_debounce_sec":
			if v, err := strconv.Atoi(val); err == nil && v >= 1 && v <= 120 {
				cfg.PowerDebounceSec = v
			}
		case "temp_alert_c":
			if v, err := strconv.ParseFloat(val, 64); err == nil && v >= 0 && v <= 80 {
				cfg.TempAlertC = v
			}
		case "cpu_temp_alert_c":
			if v, err := strconv.ParseFloat(val, 64); err == nil && v >= 0 && v <= 105 {
				cfg.CPUTempAlertC = v
			}
		case "low_battery_alert_pct":
			if v, err := strconv.Atoi(val); err == nil && v >= 0 && v <= 95 {
				cfg.LowBatteryAlertPct = v
			}
		case "high_battery_alert_pct":
			if v, err := strconv.Atoi(val); err == nil && v >= 0 && v <= 100 {
				cfg.HighBatteryAlertPct = v
			}
		case "boot_notify":
			cfg.BootNotify = parseBoolVal(val)
		case "reboot_confirm_sec":
			if v, err := strconv.Atoi(val); err == nil && v >= 10 && v <= 300 {
				cfg.RebootConfirmSec = v
			}
		case "auto_bypass":
			cfg.AutoBypass = parseBoolVal(val)
		case "bypass_enable_pct":
			if v, err := strconv.Atoi(val); err == nil && v >= 30 && v <= 100 {
				cfg.BypassEnablePct = v
			}
		case "bypass_disable_pct":
			if v, err := strconv.Atoi(val); err == nil && v >= 10 && v <= 90 {
				cfg.BypassDisablePct = v
			}
		case "bypass_node":
			if val != "" {
				cfg.BypassNode = val
			}
		case "wireless_guard":
			cfg.WirelessGuard = parseBoolVal(val)
		case "guard_keep_wifi":
			cfg.GuardKeepWifi = parseBoolVal(val)
		case "guard_keep_data":
			cfg.GuardKeepData = parseBoolVal(val)
		case "guard_keep_hotspot":
			cfg.GuardKeepHotspot = parseBoolVal(val)
		case "guard_keep_location":
			cfg.GuardKeepLocation = parseBoolVal(val)
		case "guard_disable_bt":
			cfg.GuardDisableBT = parseBoolVal(val)
		case "guard_disable_nfc":
			cfg.GuardDisableNFC = parseBoolVal(val)
		case "guard_disable_airplane":
			cfg.GuardDisableAirplane = parseBoolVal(val)
		case "auto_screen_off_sec":
			if v, err := strconv.Atoi(val); err == nil && v >= 0 && v <= 86400 {
				cfg.AutoScreenOffSec = v
			}
		case "auto_adb_tcp_port":
			if v, err := strconv.Atoi(val); err == nil && v >= 0 && v <= 65535 {
				cfg.AutoADBTCPPort = v
			}
		case "keep_float_service":
			cfg.KeepFloatService = val
		case "location_alert_enabled":
			cfg.LocationAlertEnabled = parseBoolVal(val)
		case "location_alert_meters":
			if v, err := strconv.ParseFloat(val, 64); err == nil && v >= 50 && v <= 100000 {
				cfg.LocationAlertMeters = v
			}
		}
	}
	if err := sc.Err(); err != nil {
		return cfg, err
	}

	if cfg.BypassDisablePct >= cfg.BypassEnablePct {
		cfg.BypassDisablePct = 40
		cfg.BypassEnablePct = 80
	}
	if len(cfg.AllowedUserIDs) == 0 && cfg.ChatID > 0 {
		cfg.AllowedUserIDs = []int64{cfg.ChatID}
	}
	return cfg, nil
}

func (c Config) IsConfigured() bool {
	return c.BotToken != "" && c.BotToken != "YOUR_BOT_TOKEN" && c.ChatID != 0
}

func (c Config) IsUserAllowed(uid int64) bool {
	if uid <= 0 {
		return false
	}
	for _, id := range c.AllowedUserIDs {
		if id == uid {
			return true
		}
	}
	return false
}
