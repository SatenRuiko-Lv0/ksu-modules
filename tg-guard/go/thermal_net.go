package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ThermalSnapshot struct {
	CPUMaxC  float64
	SkinC    float64
	ModemC   float64
	BatteryC float64
}

type thermalZoneCache struct {
	once        sync.Once
	cpuPaths    []string
	skinPath    string
	modemPaths  []string
	batteryPath string
}

var tCache thermalZoneCache

func (c *thermalZoneCache) init() {
	c.once.Do(func() {
		zones, err := filepath.Glob("/sys/class/thermal/thermal_zone*")
		if err != nil {
			return
		}
		for _, z := range zones {
			ztype := strings.ToLower(readStrFile(filepath.Join(z, "type")))
			if ztype == "" {
				continue
			}
			tp := filepath.Join(z, "temp")
			switch {
			case strings.HasPrefix(ztype, "cpu-") || strings.HasPrefix(ztype, "cpuss-"):
				// Skip duplicate "-step" zones if "-usr" exists (saves half the sysfs reads!)
				if !strings.HasSuffix(ztype, "-step") {
					c.cpuPaths = append(c.cpuPaths, tp)
				}
			case strings.Contains(ztype, "modem-skin") || strings.Contains(ztype, "modem"):
				c.modemPaths = append(c.modemPaths, tp)
			case strings.Contains(ztype, "skin-msm") || ztype == "skin-therm" || strings.HasPrefix(ztype, "skin-"):
				if c.skinPath == "" || strings.Contains(ztype, "skin-msm") {
					c.skinPath = tp
				}
			case ztype == "battery":
				c.batteryPath = tp
			}
		}
	})
}

func readTempFileC(path string) float64 {
	if path == "" {
		return 0
	}
	v, err := strconv.ParseFloat(readStrFile(path), 64)
	if err != nil || v <= 0 {
		return 0
	}
	if v > 1000 {
		v /= 1000.0
	} else if v > 200 {
		v /= 10.0
	}
	if v < 5 || v > 130 {
		return 0
	}
	return v
}

// ReadThermalSnapshot reads only ~10 cached sysfs temp paths (~0.1ms, zero Glob overhead).
func ReadThermalSnapshot() ThermalSnapshot {
	tCache.init()
	var t ThermalSnapshot
	for _, p := range tCache.cpuPaths {
		if c := readTempFileC(p); c > t.CPUMaxC {
			t.CPUMaxC = c
		}
	}
	for _, p := range tCache.modemPaths {
		if c := readTempFileC(p); c > t.ModemC {
			t.ModemC = c
		}
	}
	t.SkinC = readTempFileC(tCache.skinPath)
	t.BatteryC = readTempFileC(tCache.batteryPath)
	if t.BatteryC == 0 {
		if bv := atoiDefault(readStrFile("/sys/class/power_supply/battery/temp"), 0); bv > 0 {
			t.BatteryC = float64(bv) / 10.0
		}
	}
	return t
}

func (t ThermalSnapshot) FormatLine() string {
	var parts []string
	if t.CPUMaxC > 0 {
		parts = append(parts, fmt.Sprintf("CPU <b>%.1f℃</b>", t.CPUMaxC))
	}
	if t.BatteryC > 0 {
		parts = append(parts, fmt.Sprintf("电池 <b>%.1f℃</b>", t.BatteryC))
	}
	if t.SkinC > 0 {
		parts = append(parts, fmt.Sprintf("机身 %.1f℃", t.SkinC))
	}
	if t.ModemC > 0 {
		parts = append(parts, fmt.Sprintf("基带 %.1f℃", t.ModemC))
	}
	if len(parts) == 0 {
		return "未知"
	}
	return strings.Join(parts, " · ")
}

func (t ThermalSnapshot) FormatCompactLine() string {
	var parts []string
	if t.CPUMaxC > 0 {
		parts = append(parts, fmt.Sprintf("CPU <b>%.0f℃</b>", t.CPUMaxC))
	}
	if t.BatteryC > 0 {
		parts = append(parts, fmt.Sprintf("电池 <b>%.0f℃</b>", t.BatteryC))
	}
	if t.SkinC > 0 {
		parts = append(parts, fmt.Sprintf("机身 %.0f℃", t.SkinC))
	}
	if len(parts) == 0 {
		return "未知"
	}
	return strings.Join(parts, " · ")
}

type NetRateSnapshot struct {
	Iface   string
	RxBps   float64
	TxBps   float64
	RxTotal uint64
	TxTotal uint64
}

type NetRateTracker struct {
	mu      sync.RWMutex
	iface   string
	lastRx  uint64
	lastTx  uint64
	lastAt  time.Time
	current NetRateSnapshot
}

func NewNetRateTracker() *NetRateTracker {
	return &NetRateTracker{}
}

func readProcNetDev() map[string][2]uint64 {
	out := make(map[string][2]uint64)
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		name := strings.TrimSpace(line[:colon])
		fields := strings.Fields(line[colon+1:])
		if len(fields) < 9 {
			continue
		}
		rx, _ := strconv.ParseUint(fields[0], 10, 64)
		tx, _ := strconv.ParseUint(fields[8], 10, 64)
		out[name] = [2]uint64{rx, tx}
	}
	return out
}

func (nt *NetRateTracker) Run(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	nt.sample(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			nt.sample(ctx)
		}
	}
}

func (nt *NetRateTracker) sample(ctx context.Context) {
	devs := readProcNetDev()
	if len(devs) == 0 {
		return
	}
	bestIface := ""
	var bestBytes uint64
	for name, cnt := range devs {
		if strings.HasPrefix(name, "rmnet_data") || name == "wlan0" || strings.HasPrefix(name, "ccmni") {
			sum := cnt[0] + cnt[1]
			if sum > bestBytes {
				bestBytes = sum
				bestIface = name
			}
		}
	}
	if bestIface == "" {
		return
	}
	cnt := devs[bestIface]
	now := time.Now()

	nt.mu.Lock()
	defer nt.mu.Unlock()
	var rxBps, txBps float64
	if nt.iface == bestIface && !nt.lastAt.IsZero() {
		dt := now.Sub(nt.lastAt).Seconds()
		if dt > 0.5 && cnt[0] >= nt.lastRx && cnt[1] >= nt.lastTx {
			rxBps = float64(cnt[0]-nt.lastRx) / dt
			txBps = float64(cnt[1]-nt.lastTx) / dt
		}
	}
	nt.iface = bestIface
	nt.lastRx = cnt[0]
	nt.lastTx = cnt[1]
	nt.lastAt = now
	nt.current = NetRateSnapshot{
		Iface:   bestIface,
		RxBps:   rxBps,
		TxBps:   txBps,
		RxTotal: cnt[0],
		TxTotal: cnt[1],
	}
}

func (nt *NetRateTracker) Get() NetRateSnapshot {
	if nt == nil {
		return NetRateSnapshot{}
	}
	nt.mu.RLock()
	defer nt.mu.RUnlock()
	return nt.current
}

func formatSpeed(bps float64) string {
	switch {
	case bps >= 1024*1024:
		return fmt.Sprintf("%.2f MB/s", bps/(1024*1024))
	case bps >= 1024:
		return fmt.Sprintf("%.1f KB/s", bps/1024)
	default:
		return fmt.Sprintf("%.0f B/s", bps)
	}
}

func formatBytes(b uint64) string {
	f := float64(b)
	switch {
	case f >= 1024*1024*1024:
		return fmt.Sprintf("%.2f GB", f/(1024*1024*1024))
	case f >= 1024*1024:
		return fmt.Sprintf("%.1f MB", f/(1024*1024))
	case f >= 1024:
		return fmt.Sprintf("%.1f KB", f/1024)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

type ConnectedClient struct {
	Kind  string
	IP    string
	MAC   string
	State string
}

func ReadConnectedClients(ctx context.Context) []ConnectedClient {
	var clients []ConnectedClient
	for _, item := range []struct {
		dev  string
		kind string
	}{
		{"wlan2", "热点"},
		{"eth0", "有线"},
	} {
		out := cmdOut(ctx, 2*time.Second, "/system/bin/ip", "-4", "neigh", "show", "dev", item.dev)
		for _, line := range strings.Split(out, "\n") {
			f := strings.Fields(line)
			if len(f) < 4 {
				continue
			}
			state := f[len(f)-1]
			if state != "REACHABLE" && state != "DELAY" && state != "STALE" && state != "PROBE" {
				continue
			}
			mac := ""
			for i := 0; i < len(f)-1; i++ {
				if f[i] == "lladdr" {
					mac = f[i+1]
					break
				}
			}
			clients = append(clients, ConnectedClient{
				Kind:  item.kind,
				IP:    f[0],
				MAC:   mac,
				State: state,
			})
		}
	}
	return clients
}
