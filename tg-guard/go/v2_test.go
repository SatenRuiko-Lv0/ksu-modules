package main

import (
	"math"
	"strings"
	"testing"
)

func TestParseSignalStrengthLine(t *testing.T) {
	lte := `mSignalStrength=SignalStrength:{mLte=CellSignalStrengthLte: rssi=-51 rsrp=-68 rsrq=-9 rssnr=21 cqi=2147483647 level=4,mNr=CellSignalStrengthNr:{ ssRsrp = 2147483647 ssRsrq = 2147483647 ssSinr = 2147483647 level = 0 },primary=CellSignalStrengthLte}`
	isNR, rsrp, rsrq, sinr, rssi, lvl, ok := parseSignalStrengthLine(lte)
	if !ok || isNR || rsrp != -68 || rsrq != -9 || sinr != 21 || rssi != -51 || lvl != 4 {
		t.Fatalf("unexpected LTE parse: ok=%v isNR=%v rsrp=%d rsrq=%d sinr=%d rssi=%d lvl=%d", ok, isNR, rsrp, rsrq, sinr, rssi, lvl)
	}

	nr := `mSignalStrength=SignalStrength:{mLte=CellSignalStrengthLte: rssi=2147483647 rsrp=2147483647 rsrq=2147483647 rssnr=2147483647 level=0,mNr=CellSignalStrengthNr:{ ssRsrp = -90 ssRsrq = -11 ssSinr = 16 level = 3 },primary=CellSignalStrengthNr}`
	isNR, rsrp, rsrq, sinr, _, lvl, ok = parseSignalStrengthLine(nr)
	if !ok || !isNR || rsrp != -90 || rsrq != -11 || sinr != 16 || lvl != 3 {
		t.Fatalf("unexpected NR parse: ok=%v isNR=%v rsrp=%d rsrq=%d sinr=%d lvl=%d", ok, isNR, rsrp, rsrq, sinr, lvl)
	}
}

func TestLocationParseAndCoordTransform(t *testing.T) {
	dump := `
      last location=Location[network 39.908700,116.397500 hAcc=95.0 et=+6h52m31s347ms alt=0.0]
      last location=Location[network 39.908800,116.397600 hAcc=40.0 et=+6h52m20s000ms alt=0.0]
`
	loc := ParseLocationDump(dump, 6*3600+52*60+40)
	if !loc.Available || loc.Provider != "network" || loc.AccuracyM != 40.0 || loc.Coarse {
		t.Fatalf("expected more accurate recent fix, got %+v", loc)
	}
	redacted := `last location=Location[network 39.90****,116.39**** hAcc=95.0 et=+6h52m31s347ms]`
	rloc := ParseLocationDump(redacted, 6*3600+52*60+40)
	if !rloc.Available || !rloc.Coarse {
		t.Fatalf("expected coarse fallback parse on redacted dump, got %+v", rloc)
	}
	binderJSON := `[{"provider":"network","lat":39.908712,"lon":116.397534,"acc":35.5,"et_ns":24751000000000,"time_ms":0}]`
	bloc := ParseBinderLocations(binderJSON, 24760)
	if !bloc.Available || bloc.Coarse || math.Abs(bloc.Lat-39.908712) > 1e-6 {
		t.Fatalf("expected full precision binder location, got %+v", bloc)
	}

	gcjLat, gcjLon := WGS84ToGCJ02(39.9087, 116.3975)
	if math.Abs(gcjLat-39.9101) > 0.002 || math.Abs(gcjLon-116.4037) > 0.002 {
		t.Fatalf("unexpected GCJ-02 transform: %.6f, %.6f", gcjLat, gcjLon)
	}
	bdLat, bdLon := GCJ02ToBD09(gcjLat, gcjLon)
	if bdLat <= gcjLat || bdLon <= gcjLon {
		t.Fatalf("unexpected BD-09 transform: %.6f, %.6f", bdLat, bdLon)
	}

	dist := HaversineMeters(39.9087, 116.3975, 39.9132, 116.3975)
	if dist < 480 || dist > 520 {
		t.Fatalf("expected ~500m haversine, got %.1f", dist)
	}
}

func TestParseAndroidElapsed(t *testing.T) {
	got := parseAndroidElapsed("6h52m31s500ms")
	want := float64(6*3600+52*60+31) + 0.5
	if math.Abs(got-want) > 0.01 {
		t.Fatalf("got %.3f want %.3f", got, want)
	}
}

func TestBuildADBFirewallScript(t *testing.T) {
	if s := buildADBFirewallScript(0); s != "" {
		t.Fatalf("expected empty script for port 0, got %q", s)
	}
	if s := buildADBFirewallScript(70000); s != "" {
		t.Fatalf("expected empty script for port 70000, got %q", s)
	}
	s := buildADBFirewallScript(5555)
	for _, want := range []string{
		"port=5555",
		"/system/bin/iptables",
		"/system/bin/ip6tables",
		"-w 3 -N TG_GUARD_ADB",
		"-i rmnet+ -j DROP",
		"-s 192.168.0.0/16 -j RETURN",
		"-s fc00::/7 -j RETURN",
		"-s fe80::/10 -j RETURN",
		"-A TG_GUARD_ADB -j DROP",
		"-I INPUT 1 -p tcp --dport \"$port\" -j TG_GUARD_ADB",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("script missing %q", want)
		}
	}
	if strings.Index(s, "-s 192.168.0.0/16 -j RETURN") > strings.Index(s, "-A TG_GUARD_ADB -j DROP") {
		t.Fatalf("LAN RETURN must precede default DROP")
	}
}

func TestClassifyAllowedMode(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"LTE|LTE_CA", "4g"},
		{"GPRS|EDGE|LTE|LTE_CA|NR", "5g4g"},
		{"NR", "5g"},
		{"get-allowed-network-types-for-users: No valid subscription found.", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := ClassifyAllowedMode(tc.in); got != tc.want {
			t.Fatalf("ClassifyAllowedMode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSMSCRetryDedup(t *testing.T) {
	var st State
	base := int64(1798170000)

	// 1. Carrier SMSC retry hours later with identical (address, date_sent_ms, body) MUST be deduped.
	m1 := SMSMessage{ID: 159, Address: "10010", DateMS: 1798169843658, DateSentMS: 1798168389000, Body: "【中国联通】话费余额通知"}
	mRetry := SMSMessage{ID: 161, Address: "10010", DateMS: 1798176277591, DateSentMS: 1798168389000, Body: "【中国联通】话费余额通知"}
	fp1, ttl1 := smsDedupKey(m1)
	if st.IsDuplicateSMS(fp1, base, ttl1) {
		t.Fatal("first message must not be duplicate")
	}
	st.MarkSMSFingerprint(fp1, base)

	fpRetry, ttlRetry := smsDedupKey(mRetry)
	if fpRetry != fp1 || !st.IsDuplicateSMS(fpRetry, base+7200, ttlRetry) {
		t.Fatalf("expected SMSC retry 2h later to be deduped (fp1=%s fpRetry=%s)", fp1, fpRetry)
	}

	// 2. Legitimate new reply with identical body but DIFFERENT date_sent_ms MUST NOT be deduped.
	mNew := SMSMessage{ID: 171, Address: "10010", DateMS: 1798183027796, DateSentMS: 1798169455000, Body: "【中国联通】话费余额通知"}
	fpNew, ttlNew := smsDedupKey(mNew)
	if st.IsDuplicateSMS(fpNew, base+7200, ttlNew) {
		t.Fatal("new SMS with different date_sent_ms must NOT be deduped")
	}

	// 3. Fallback when date_sent_ms==0: dedup within 5 min, allow after 5 min.
	mNoSent := SMSMessage{ID: 200, Address: "10010", DateMS: 1798180000000, DateSentMS: 0, Body: "无时间戳测试"}
	fpNS, ttlNS := smsDedupKey(mNoSent)
	st.MarkSMSFingerprint(fpNS, base)
	if !st.IsDuplicateSMS(fpNS, base+120, ttlNS) {
		t.Fatal("expected duplicate within 5min when date_sent_ms==0")
	}
	if st.IsDuplicateSMS(fpNS, base+301, ttlNS) {
		t.Fatal("expected duplicate window to expire after 5min when date_sent_ms==0")
	}

	// 4. ParseSMSContentQuery with date_sent column.
	raw := "Row: 0 _id=160, address=10010, date=1798176236470, date_sent=1798169842000, sub_id=1, body=测试正文"
	parsed := ParseSMSContentQuery(raw)
	if len(parsed) != 1 || parsed[0].DateSentMS != 1798169842000 || parsed[0].SubID != 1 || parsed[0].Body != "测试正文" {
		t.Fatalf("unexpected parsed SMS with date_sent: %+v", parsed)
	}
}
