package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type LocationSnapshot struct {
	Available  bool
	Provider   string
	Lat        float64 // WGS-84
	Lon        float64 // WGS-84
	AccuracyM  float64
	ElapsedSec float64
	AgeSec     float64
	Coarse     bool // true only if fell back to redacted dumpsys
}

type binderLocRow struct {
	Provider string  `json:"provider"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	Acc      float64 `json:"acc"`
	EtNs     int64   `json:"et_ns"`
	TimeMs   int64   `json:"time_ms"`
}

var (
	reLocEntry = regexp.MustCompile(`Location\[([a-zA-Z0-9_]+)\s+(-?\d+\.\d+)(\**),(-?\d+\.\d+)(\**)([^\]]*)\]`)
	reHAcc     = regexp.MustCompile(`(?:hAcc|acc)=([0-9.]+)`)
	reElapsed  = regexp.MustCompile(`et=\+([0-9dhms]+)`)
)

func parseAndroidElapsed(s string) float64 {
	var total float64
	i := 0
	for i < len(s) {
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == start {
			i++
			continue
		}
		num, _ := strconv.ParseFloat(s[start:i], 64)
		unitStart := i
		for i < len(s) && (s[i] < '0' || s[i] > '9') {
			i++
		}
		unit := s[unitStart:i]
		switch unit {
		case "d":
			total += num * 86400
		case "h":
			total += num * 3600
		case "m":
			total += num * 60
		case "s":
			total += num
		case "ms":
			total += num / 1000.0
		}
	}
	return total
}

func readUptimeSec() float64 {
	f := strings.Fields(readStrFile("/proc/uptime"))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

func pickBetterLoc(best, cand LocationSnapshot) LocationSnapshot {
	if !best.Available {
		return cand
	}
	if best.Coarse && !cand.Coarse {
		return cand
	}
	if !best.Coarse && cand.Coarse {
		return best
	}
	if cand.Provider == "gps" && best.Provider != "gps" && cand.ElapsedSec+90 >= best.ElapsedSec {
		return cand
	}
	if best.Provider == "gps" && cand.Provider != "gps" && best.ElapsedSec+90 >= cand.ElapsedSec {
		return best
	}
	if cand.ElapsedSec > best.ElapsedSec+15 {
		return cand
	}
	if math.Abs(cand.ElapsedSec-best.ElapsedSec) <= 15 && cand.AccuracyM > 0 && (best.AccuracyM == 0 || cand.AccuracyM < best.AccuracyM) {
		return cand
	}
	return best
}

func ParseBinderLocations(rawJSON string, uptimeSec float64) LocationSnapshot {
	rawJSON = strings.TrimSpace(rawJSON)
	idx := strings.IndexByte(rawJSON, '[')
	if idx < 0 {
		return LocationSnapshot{}
	}
	var rows []binderLocRow
	if err := json.Unmarshal([]byte(rawJSON[idx:]), &rows); err != nil {
		return LocationSnapshot{}
	}
	var best LocationSnapshot
	for _, r := range rows {
		if (r.Lat == 0 && r.Lon == 0) || math.Abs(r.Lat) > 90 || math.Abs(r.Lon) > 180 {
			continue
		}
		etSec := float64(r.EtNs) / 1e9
		age := -1.0
		if uptimeSec > 0 && etSec > 0 {
			age = uptimeSec - etSec
			if age < 0 {
				age = 0
			}
		} else if r.TimeMs > 0 {
			age = time.Since(time.UnixMilli(r.TimeMs)).Seconds()
			if age < 0 {
				age = 0
			}
		}
		cand := LocationSnapshot{
			Available:  true,
			Provider:   r.Provider,
			Lat:        r.Lat,
			Lon:        r.Lon,
			AccuracyM:  r.Acc,
			ElapsedSec: etSec,
			AgeSec:     age,
			Coarse:     false,
		}
		best = pickBetterLoc(best, cand)
	}
	return best
}

func ParseLocationDump(dump string, uptimeSec float64) LocationSnapshot {
	var best LocationSnapshot
	matches := reLocEntry.FindAllStringSubmatch(dump, -1)
	for _, m := range matches {
		if len(m) < 7 {
			continue
		}
		prov := m[1]
		lat, err1 := strconv.ParseFloat(m[2], 64)
		lon, err2 := strconv.ParseFloat(m[4], 64)
		if err1 != nil || err2 != nil || (lat == 0 && lon == 0) || math.Abs(lat) > 90 || math.Abs(lon) > 180 {
			continue
		}
		coarse := len(m[3]) > 0 || len(m[5]) > 0
		meta := m[6]
		acc := 0.0
		if am := reHAcc.FindStringSubmatch(meta); len(am) >= 2 {
			acc, _ = strconv.ParseFloat(am[1], 64)
		}
		et := 0.0
		if em := reElapsed.FindStringSubmatch(meta); len(em) >= 2 {
			et = parseAndroidElapsed(em[1])
		}
		age := -1.0
		if uptimeSec > 0 && et > 0 {
			age = uptimeSec - et
			if age < 0 {
				age = 0
			}
		}
		cand := LocationSnapshot{
			Available:  true,
			Provider:   prov,
			Lat:        lat,
			Lon:        lon,
			AccuracyM:  acc,
			ElapsedSec: et,
			AgeSec:     age,
			Coarse:     coarse,
		}
		best = pickBetterLoc(best, cand)
	}
	return best
}

// ReadLocationSnapshot reads FULL unredacted coordinates via Android ILocationManager Binder (uid 1000),
// falling back to dumpsys location only if Binder is unavailable.
func ReadLocationSnapshot(ctx context.Context, dexPath string) LocationSnapshot {
	uptime := readUptimeSec()
	if dexPath != "" {
		if _, err := os.Stat(dexPath); err == nil {
			out := RunDexAsSystem(ctx, dexPath, "loc")
			if loc := ParseBinderLocations(out, uptime); loc.Available {
				return loc
			}
		}
	}
	out := cmdOut(ctx, 3*time.Second, "/system/bin/sh", "-c",
		`dumpsys location 2>/dev/null | grep -E "last location=Location\[" | head -n 12`)
	return ParseLocationDump(out, uptime)
}

func outOfChina(lat, lon float64) bool {
	return lon < 72.004 || lon > 137.8347 || lat < 0.8293 || lat > 55.8271
}

func transformLat(x, y float64) float64 {
	ret := -100.0 + 2.0*x + 3.0*y + 0.2*y*y + 0.1*x*y + 0.2*math.Sqrt(math.Abs(x))
	ret += (20.0*math.Sin(6.0*x*math.Pi) + 20.0*math.Sin(2.0*x*math.Pi)) * 2.0 / 3.0
	ret += (20.0*math.Sin(y*math.Pi) + 40.0*math.Sin(y/3.0*math.Pi)) * 2.0 / 3.0
	ret += (160.0*math.Sin(y/12.0*math.Pi) + 320.0*math.Sin(y*math.Pi/30.0)) * 2.0 / 3.0
	return ret
}

func transformLon(x, y float64) float64 {
	ret := 300.0 + x + 2.0*y + 0.1*x*x + 0.1*x*y + 0.1*math.Sqrt(math.Abs(x))
	ret += (20.0*math.Sin(6.0*x*math.Pi) + 20.0*math.Sin(2.0*x*math.Pi)) * 2.0 / 3.0
	ret += (20.0*math.Sin(x*math.Pi) + 40.0*math.Sin(x/3.0*math.Pi)) * 2.0 / 3.0
	ret += (150.0*math.Sin(x/12.0*math.Pi) + 300.0*math.Sin(x/30.0*math.Pi)) * 2.0 / 3.0
	return ret
}

func WGS84ToGCJ02(lat, lon float64) (float64, float64) {
	if outOfChina(lat, lon) {
		return lat, lon
	}
	const a = 6378245.0
	const ee = 0.00669342162296594323
	dLat := transformLat(lon-105.0, lat-35.0)
	dLon := transformLon(lon-105.0, lat-35.0)
	radLat := lat / 180.0 * math.Pi
	magic := math.Sin(radLat)
	magic = 1 - ee*magic*magic
	sqrtMagic := math.Sqrt(magic)
	dLat = (dLat * 180.0) / ((a * (1 - ee)) / (magic * sqrtMagic) * math.Pi)
	dLon = (dLon * 180.0) / (a / sqrtMagic * math.Cos(radLat) * math.Pi)
	return lat + dLat, lon + dLon
}

func GCJ02ToBD09(lat, lon float64) (float64, float64) {
	const xPi = math.Pi * 3000.0 / 180.0
	z := math.Sqrt(lon*lon+lat*lat) + 0.00002*math.Sin(lat*xPi)
	theta := math.Atan2(lat, lon) + 0.000003*math.Cos(lon*xPi)
	bdLon := z*math.Cos(theta) + 0.0065
	bdLat := z*math.Sin(theta) + 0.006
	return bdLat, bdLon
}

func HaversineMeters(lat1, lon1, lat2, lon2 float64) float64 {
	const R = 6371000.0
	dLat := (lat2 - lat1) * math.Pi / 180.0
	dLon := (lon2 - lon1) * math.Pi / 180.0
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*math.Pi/180.0)*math.Cos(lat2*math.Pi/180.0)*
			math.Sin(dLon/2)*math.Sin(dLon/2)
	return R * 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}

func (l LocationSnapshot) ProviderLabel() string {
	switch strings.ToLower(l.Provider) {
	case "gps":
		return "GPS 卫星"
	case "network":
		return "Wi-Fi / 基站融合"
	case "fused":
		return "系统融合定位"
	case "passive":
		return "系统被动融合"
	default:
		return l.Provider
	}
}

func formatAge(ageSec float64) string {
	if ageSec < 0 {
		return "未知"
	}
	s := int(ageSec)
	if s < 60 {
		return fmt.Sprintf("%d 秒前", s)
	}
	if s < 3600 {
		return fmt.Sprintf("%d 分钟前", s/60)
	}
	return fmt.Sprintf("%d 小时 %d 分前", s/3600, (s%3600)/60)
}

func (l LocationSnapshot) FormatHTML(deviceName string) string {
	gcjLat, gcjLon := WGS84ToGCJ02(l.Lat, l.Lon)
	bdLat, bdLon := GCJ02ToBD09(gcjLat, gcjLon)

	amapURL := fmt.Sprintf("https://uri.amap.com/marker?position=%.6f,%.6f&name=Phone", gcjLon, gcjLat)
	baiduURL := fmt.Sprintf("https://api.map.baidu.com/marker?location=%.6f,%.6f&title=Phone&output=html&coord_type=bd09ll", bdLat, bdLon)
	googleURL := fmt.Sprintf("https://maps.google.com/?q=%.6f,%.6f", l.Lat, l.Lon)

	var b strings.Builder
	fmt.Fprintf(&b, "📍 <b>%s · 实时位置</b>\n\n", esc(deviceName))
	b.WriteString("<blockquote>")
	if l.Coarse {
		fmt.Fprintf(&b, "%s · <code>粗略 (~1km)</code> · %s\n", esc(l.ProviderLabel()), esc(formatAge(l.AgeSec)))
	} else if l.AccuracyM > 0 {
		fmt.Fprintf(&b, "%s · 精度 <code>±%.0f 米</code> · %s\n", esc(l.ProviderLabel()), l.AccuracyM, esc(formatAge(l.AgeSec)))
	} else {
		fmt.Fprintf(&b, "%s · %s\n", esc(l.ProviderLabel()), esc(formatAge(l.AgeSec)))
	}
	fmt.Fprintf(&b, "WGS-84：<code>%.6f, %.6f</code>\n", l.Lat, l.Lon)
	fmt.Fprintf(&b, "GCJ-02：<code>%.6f, %.6f</code>", gcjLat, gcjLon)
	b.WriteString("</blockquote>\n\n")
	fmt.Fprintf(&b, "🗺️ <a href=\"%s\">高德地图</a> · <a href=\"%s\">百度地图</a> · <a href=\"%s\">Google 地图</a>",
		amapURL, baiduURL, googleURL)
	return b.String()
}
