package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseSMSContentQueryMultiLineAndComma(t *testing.T) {
	sample := `Row: 0 _id=153, address=10010, date=1766628000000, sub_id=1, body=【中国联通】尊敬的用户，您的验证码为：839201，5分钟内有效。
请勿泄露给他人，如有疑问请致电10010。
Row: 1 _id=154, address=+8613800138000, date=1766628060000, sub_id=2, body=Hello, world! a=b, c=d
Second line with Row: fake text`

	msgs := ParseSMSContentQuery(sample)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(msgs))
	}
	if msgs[0].ID != 153 || msgs[0].Address != "10010" || msgs[0].SubID != 1 {
		t.Fatalf("unexpected msg[0] meta: %+v", msgs[0])
	}
	if ExtractOTP(msgs[0].Body) != "839201" {
		t.Fatalf("expected OTP 839201, got %q", ExtractOTP(msgs[0].Body))
	}
	if msgs[1].ID != 154 || msgs[1].Address != "+8613800138000" || msgs[1].SubID != 2 {
		t.Fatalf("unexpected msg[1] meta: %+v", msgs[1])
	}
	wantBody1 := "Hello, world! a=b, c=d\nSecond line with Row: fake text"
	if msgs[1].Body != wantBody1 {
		t.Fatalf("body mismatch:\ngot:  %q\nwant: %q", msgs[1].Body, wantBody1)
	}
}

func TestExtractOTPVariants(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{"【阿里云】验证码 482910，您正在登录控制台", "482910"},
		{"Your verification code is: 904512. Do not share.", "904512"},
		{"Bitget Wallet Card: Your OTP is 836582. Valid for 5 minutes.", "836582"},
		{"778899是您的登录验证码，10分钟有效", "778899"},
		{"您的话费余额为 128.50 元，感谢使用中国联通", ""},
	}
	for _, tc := range cases {
		if got := ExtractOTP(tc.body); got != tc.want {
			t.Errorf("ExtractOTP(%q) = %q, want %q", tc.body, got, tc.want)
		}
	}
}

func TestLoadConfigAndWhitelist(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	content := `# TG Guard config
bot_token: "123456:ABCDEF_test"
chat_id: 5592909276
device_name: "一加8T" # inline comment
temp_alert_c: 43.5
pd_drop_alert: true
sms_send: true
`
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.IsConfigured() {
		t.Fatal("expected IsConfigured=true")
	}
	if cfg.DeviceName != "一加8T" || cfg.TempAlertC != 43.5 {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}
	if !cfg.IsUserAllowed(5592909276) || cfg.IsUserAllowed(999999) {
		t.Fatalf("whitelist failed: %+v", cfg.AllowedUserIDs)
	}
}

func TestPowerModeLabel(t *testing.T) {
	pdBypass := PowerSnapshot{Available: true, USBOnline: true, PDActive: true, USBRealType: "USB_PD", BatteryStatus: "Not charging", BatteryCurrMA: 0}
	if got := pdBypass.ModeLabel(); got != "🟢 PD 旁路停充" {
		t.Fatalf("unexpected pdBypass label: %s", got)
	}
	usbDirect := PowerSnapshot{Available: true, USBOnline: true, PDActive: false, USBRealType: "USB", BatteryStatus: "Charging", BatteryCurrMA: 500}
	if got := usbDirect.ModeLabel(); got != "⚠️ USB 直充（USB，非 PD）" {
		t.Fatalf("unexpected usbDirect label: %s", got)
	}
}

func TestReplyMapCapAndSenderFallback(t *testing.T) {
	var st State
	for i := int64(1); i <= 250; i++ {
		st.PutReplyTarget(i, SMSReplyTarget{Address: "10010", SubID: 1, SentAt: i})
	}
	if len(st.ReplyMap) != maxReplyMapEntries {
		t.Fatalf("expected %d entries, got %d", maxReplyMapEntries, len(st.ReplyMap))
	}
	if _, ok := st.ReplyMap[1]; ok {
		t.Fatal("expected oldest entry 1 to be pruned")
	}
	if _, ok := st.ReplyMap[250]; !ok {
		t.Fatal("expected newest entry 250 to remain")
	}
	for _, sample := range []struct {
		msg  string
		want string
	}{
		{"📩 [一加8T] 收到新短信\n👤 发件人：+8613800138000\n📱 卡槽：SIM1", "+8613800138000"},
		{"📩 10010 · SIM1 · 联通 · 15:17\n正文内容", "10010"},
		{"📨 +8613061255140 · SIM1 · 5G消息 · 15:17\n正文内容", "+8613061255140"},
	} {
		m := reForwardedSender.FindStringSubmatch(sample.msg)
		if len(m) < 2 || m[1] != sample.want {
			t.Fatalf("fallback sender regex failed for %q: got %v want %q", sample.msg, m, sample.want)
		}
	}
}
