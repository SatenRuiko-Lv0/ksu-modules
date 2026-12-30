package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type SMSMessage struct {
	ID         int64  `json:"id"`
	Address    string `json:"address"`
	DateMS     int64  `json:"date_ms"`
	DateSentMS int64  `json:"date_sent_ms,omitempty"`
	SubID      int    `json:"sub_id"`
	Body       string `json:"body"`
	IsRCS      bool   `json:"is_rcs,omitempty"`
}

// smsDedupKey builds an opaque content fingerprint for carrier SMSC retry deduplication.
// - When date_sent_ms > 0 (SMSC origin timestamp), retries hours/days later share the exact same
//   (address, date_sent_ms, body) while legitimate new replies have a different date_sent_ms (7d TTL).
// - When date_sent_ms == 0, fall back to (address, body) with a short 5-minute burst window.
func smsDedupKey(m SMSMessage) (key string, ttlSec int64) {
	addr := strings.TrimSpace(m.Address)
	sum := sha256.Sum256([]byte(strings.TrimSpace(m.Body)))
	bodyHex := hex.EncodeToString(sum[:12])
	kind := "sms"
	if m.IsRCS {
		kind = "rcs"
	}
	if m.DateSentMS > 0 {
		return fmt.Sprintf("s:%s:%s:%d:%s", kind, addr, m.DateSentMS, bodyHex), 7 * 86400
	}
	return fmt.Sprintf("b:%s:%s:%s", kind, addr, bodyHex), 300
}

type SimInfo struct {
	SubID       int
	SlotIndex   int // 0=SIM1, 1=SIM2, -1=inactive
	DisplayName string
	CarrierName string
}

var (
	reRowStart   = regexp.MustCompile(`(?m)^Row:\s+\d+\s+_id=(\d+),\s+address=(.*?),\s+date=(\d+),(?:\s+date_sent=(\d+),)?\s+sub_id=(-?\d+),\s+body=`)
	reSimRow     = regexp.MustCompile(`(?m)^Row:\s+\d+\s+_id=(\d+),\s+sim_id=(-?\d+),\s+display_name=(.*?),\s+carrier_name=(.*)$`)
	reOTPContext = regexp.MustCompile(`(?i)(?:验证码|校验码|动态码|动态密码|确认码|安全码|随机码|激活码|登录码|短信码|提取码|verification\s*code|auth\s*code|passcode|otp|code)(?:\s*(?:is|for|为|是|：|:))?[^0-9A-Za-z]{0,8}(\d{4,8})\b`)
	reOTPReverse = regexp.MustCompile(`\b(\d{4,8})\b[^0-9]{0,12}(?:为|是|的)?(?:您的)?(?:验证码|校验码|动态码|动态密码|确认码|安全码|verification|code|otp)`)
	rePhoneValid = regexp.MustCompile(`^\+?[0-9][0-9 \-]{1,24}$`)
)

func ParseSMSContentQuery(out string) []SMSMessage {
	locs := reRowStart.FindAllStringSubmatchIndex(out, -1)
	if len(locs) == 0 {
		return nil
	}
	msgs := make([]SMSMessage, 0, len(locs))
	for i, loc := range locs {
		id, _ := strconv.ParseInt(out[loc[2]:loc[3]], 10, 64)
		addr := strings.TrimSpace(out[loc[4]:loc[5]])
		dateMS, _ := strconv.ParseInt(out[loc[6]:loc[7]], 10, 64)
		var dateSentMS int64
		if loc[8] >= 0 && loc[9] >= 0 {
			dateSentMS, _ = strconv.ParseInt(out[loc[8]:loc[9]], 10, 64)
		}
		subID, _ := strconv.Atoi(out[loc[10]:loc[11]])

		bodyStart := loc[1]
		bodyEnd := len(out)
		if i+1 < len(locs) {
			bodyEnd = locs[i+1][0]
		}
		body := strings.TrimRight(out[bodyStart:bodyEnd], "\r\n")
		msgs = append(msgs, SMSMessage{
			ID:         id,
			Address:    addr,
			DateMS:     dateMS,
			DateSentMS: dateSentMS,
			SubID:      subID,
			Body:       body,
		})
	}
	sort.Slice(msgs, func(i, j int) bool { return msgs[i].ID < msgs[j].ID })
	return msgs
}

func ExtractOTP(body string) string {
	if m := reOTPContext.FindStringSubmatch(body); len(m) >= 2 {
		return m[1]
	}
	if m := reOTPReverse.FindStringSubmatch(body); len(m) >= 2 {
		return m[1]
	}
	return ""
}

func QuerySimList(ctx context.Context) []SimInfo {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "/system/bin/content", "query",
		"--uri", "content://telephony/siminfo",
		"--projection", "_id:sim_id:display_name:carrier_name",
	).Output()
	if err != nil {
		return nil
	}
	var sims []SimInfo
	for _, m := range reSimRow.FindAllStringSubmatch(string(out), -1) {
		subID, _ := strconv.Atoi(m[1])
		slotIdx, _ := strconv.Atoi(m[2])
		sims = append(sims, SimInfo{
			SubID:       subID,
			SlotIndex:   slotIdx,
			DisplayName: strings.TrimSpace(m[3]),
			CarrierName: strings.TrimSpace(m[4]),
		})
	}
	return sims
}

func FormatSimInfoList(ctx context.Context) string {
	sims := QuerySimList(ctx)
	var active []SimInfo
	for _, s := range sims {
		if s.SlotIndex >= 0 {
			active = append(active, s)
		}
	}
	if len(active) == 0 {
		return "未检测到在位 SIM 卡"
	}
	sort.Slice(active, func(i, j int) bool { return active[i].SlotIndex < active[j].SlotIndex })
	var b strings.Builder
	for i, s := range active {
		if i > 0 {
			b.WriteByte('\n')
		}
		name := s.DisplayName
		if name == "" || name == "NULL" {
			name = s.CarrierName
		}
		fmt.Fprintf(&b, "• <b>SIM%d</b>（sub_id=%d）：%s", s.SlotIndex+1, s.SubID, esc(name))
		if s.CarrierName != "" && s.CarrierName != "NULL" && s.CarrierName != name {
			fmt.Fprintf(&b, " · %s", esc(s.CarrierName))
		}
	}
	return b.String()
}

type SMSWatcher struct {
	app      *App
	dexPath  string
	mu       sync.Mutex
	simCache map[int]SimInfo
}

func NewSMSWatcher(app *App, dexPath string) *SMSWatcher {
	return &SMSWatcher{
		app:      app,
		dexPath:  dexPath,
		simCache: make(map[int]SimInfo),
	}
}

func (w *SMSWatcher) refreshSimCache(ctx context.Context) {
	sims := QuerySimList(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range sims {
		w.simCache[s.SubID] = s
	}
}

func (w *SMSWatcher) simLabel(ctx context.Context, subID int) string {
	if subID <= 0 {
		return "SIM"
	}
	w.mu.Lock()
	s, ok := w.simCache[subID]
	w.mu.Unlock()
	if !ok {
		w.refreshSimCache(ctx)
		w.mu.Lock()
		s, ok = w.simCache[subID]
		w.mu.Unlock()
	}
	if !ok {
		return fmt.Sprintf("SIM(sub=%d)", subID)
	}
	slot := ""
	if s.SlotIndex >= 0 {
		slot = fmt.Sprintf("SIM%d", s.SlotIndex+1)
	}
	name := s.DisplayName
	if name == "" || name == "NULL" {
		name = s.CarrierName
	}
	if slot != "" && name != "" && name != "NULL" {
		return fmt.Sprintf("%s · %s", slot, name)
	}
	if name != "" && name != "NULL" {
		return name
	}
	if slot != "" {
		return slot
	}
	return fmt.Sprintf("SIM(sub=%d)", subID)
}

func (w *SMSWatcher) runSmsCtl(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	fullArgs := append([]string{"/system/bin", "SmsCtl"}, args...)
	cmd := exec.CommandContext(cctx, "/system/bin/app_process", fullArgs...)
	cmd.Dir = "/"
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "CLASSPATH=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "CLASSPATH="+filepath.Clean(w.dexPath))
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (w *SMSWatcher) queryMaxInboxID(ctx context.Context) (int64, error) {
	// Primary: direct read-only SQLite via SmsCtl.dex (bypasses ColorOS VerificationCode SmsProvider filter)
	if out, err := w.runSmsCtl(ctx, 6*time.Second, "max-id"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "MAX_ID=") {
				if v, err := strconv.ParseInt(strings.TrimPrefix(line, "MAX_ID="), 10, 64); err == nil {
					return v, nil
				}
			}
		}
	}
	// Fallback: content query
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "/system/bin/content", "query",
		"--uri", "content://sms/inbox",
		"--projection", "_id:address:date:sub_id:body",
		"--sort", "_id DESC LIMIT 1",
	).Output()
	if err != nil {
		return 0, err
	}
	msgs := ParseSMSContentQuery(string(out))
	if len(msgs) == 0 {
		return 0, nil
	}
	return msgs[0].ID, nil
}

func (w *SMSWatcher) queryNewInbox(ctx context.Context, afterID int64) ([]SMSMessage, error) {
	// Primary: direct read-only SQLite via SmsCtl.dex (sees ALL SMS including ColorOS-protected OTPs!)
	out, err := w.runSmsCtl(ctx, 8*time.Second, "query", strconv.FormatInt(afterID, 10))
	if err == nil {
		if start := strings.IndexByte(out, '['); start >= 0 {
			var msgs []SMSMessage
			if jerr := json.Unmarshal([]byte(out[start:]), &msgs); jerr == nil {
				sort.Slice(msgs, func(i, j int) bool { return msgs[i].ID < msgs[j].ID })
				return msgs, nil
			}
		}
	}
	// Fallback: content query
	cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	raw, cerr := exec.CommandContext(cctx, "/system/bin/content", "query",
		"--uri", "content://sms/inbox",
		"--where", fmt.Sprintf("_id > %d", afterID),
		"--projection", "_id:address:date:date_sent:sub_id:body",
		"--sort", "_id ASC",
	).Output()
	if cerr != nil {
		if err != nil {
			return nil, fmt.Errorf("SmsCtl query failed (%v) and content fallback failed (%v)", err, cerr)
		}
		return nil, cerr
	}
	return ParseSMSContentQuery(string(raw)), nil
}

func (w *SMSWatcher) queryMaxRCSID(ctx context.Context) (int64, error) {
	out, err := w.runSmsCtl(ctx, 6*time.Second, "rcs-max-id")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "RCS_MAX_ID=") {
			return strconv.ParseInt(strings.TrimPrefix(line, "RCS_MAX_ID="), 10, 64)
		}
	}
	return 0, nil
}

func (w *SMSWatcher) queryNewRCS(ctx context.Context, afterID int64) ([]SMSMessage, error) {
	out, err := w.runSmsCtl(ctx, 8*time.Second, "rcs-query", strconv.FormatInt(afterID, 10))
	if err != nil {
		return nil, err
	}
	start := strings.IndexByte(out, '[')
	if start < 0 {
		return nil, nil
	}
	var msgs []SMSMessage
	if err := json.Unmarshal([]byte(out[start:]), &msgs); err != nil {
		return nil, err
	}
	sort.Slice(msgs, func(i, j int) bool { return msgs[i].ID < msgs[j].ID })
	return msgs, nil
}

func (w *SMSWatcher) Run(ctx context.Context) {
	w.refreshSimCache(ctx)

	// On very first run, baseline to current max IDs so old messages are not flooded.
	st := w.app.state.Get()
	if st.LastSMSID == 0 {
		if maxID, err := w.queryMaxInboxID(ctx); err == nil && maxID > 0 {
			_ = w.app.state.Update(func(s *State) {
				if s.LastSMSID == 0 {
					s.LastSMSID = maxID
				}
			})
			logf("INFO", "SMS baseline initialized at _id=%d", maxID)
		}
	} else {
		w.processPendingSMS(ctx)
	}

	if !st.RCSBaselineDone {
		if maxRCS, err := w.queryMaxRCSID(ctx); err == nil {
			_ = w.app.state.Update(func(s *State) {
				if !s.RCSBaselineDone {
					s.LastRCSID = maxRCS
					s.RCSBaselineDone = true
				}
			})
			logf("INFO", "5G RCS baseline initialized at _id=%d", maxRCS)
		}
	} else {
		w.processPendingRCS(ctx)
	}

	dirs := []string{
		"/data/user_de/0/com.android.providers.telephony/databases",
		"/data/data/com.android.providers.telephony/databases",
		"/data/data/com.android.mms/databases",
	}
	notify := make(chan string, 32)
	go WatchDirFiles(ctx, dirs, func(_, name string) bool {
		return strings.HasPrefix(name, "mmssms.db") || strings.HasPrefix(name, "bugle_db")
	}, notify)

	var debounce *time.Timer
	debounceCh := make(chan struct{}, 1)

	for {
		select {
		case <-ctx.Done():
			if debounce != nil {
				debounce.Stop()
			}
			return
		case <-notify:
			if debounce != nil {
				debounce.Stop()
			}
			debounce = time.AfterFunc(450*time.Millisecond, func() {
				select {
				case debounceCh <- struct{}{}:
				default:
				}
			})
		case <-debounceCh:
			if w.app.GetConfig().SMSForward {
				w.processPendingSMS(ctx)
				w.processPendingRCS(ctx)
			}
		}
	}
}

func (w *SMSWatcher) processPendingSMS(ctx context.Context) {
	cfg := w.app.GetConfig()
	if !cfg.SMSForward {
		return
	}
	lastID := w.app.state.Get().LastSMSID
	msgs, err := w.queryNewInbox(ctx, lastID)
	if err != nil {
		logf("WARN", "queryNewInbox failed: %v", err)
		return
	}
	w.forwardBatch(ctx, cfg, msgs, false)
}

func (w *SMSWatcher) processPendingRCS(ctx context.Context) {
	cfg := w.app.GetConfig()
	if !cfg.SMSForward {
		return
	}
	st := w.app.state.Get()
	if !st.RCSBaselineDone {
		return
	}
	msgs, err := w.queryNewRCS(ctx, st.LastRCSID)
	if err != nil {
		logf("WARN", "queryNewRCS failed: %v", err)
		return
	}
	w.forwardBatch(ctx, cfg, msgs, true)
}

func (w *SMSWatcher) forwardBatch(ctx context.Context, cfg Config, msgs []SMSMessage, isRCS bool) {
	if len(msgs) == 0 {
		return
	}
	kind := "SMS"
	if isRCS {
		kind = "5G-RCS"
	}
	for _, m := range msgs {
		nowUnix := time.Now().Unix()
		fp, ttlSec := smsDedupKey(m)
		if st := w.app.state.Get(); st.IsDuplicateSMS(fp, nowUnix, ttlSec) {
			_ = w.app.state.Update(func(s *State) {
				if isRCS {
					if m.ID > s.LastRCSID {
						s.LastRCSID = m.ID
					}
				} else {
					if m.ID > s.LastSMSID {
						s.LastSMSID = m.ID
					}
				}
			})
			logf("INFO", "skipped duplicate %s SMSC retry _id=%d from=%s date_sent=%d", kind, m.ID, m.Address, m.DateSentMS)
			continue
		}

		text, otp := w.formatSMSHTML(ctx, cfg.DeviceName, m)
		var markup any
		if otp != "" {
			markup = &InlineKeyboardMarkup{
				InlineKeyboard: [][]InlineButton{
					{
						{
							Text:     "📋 复制验证码 " + otp,
							CopyText: &CopyTextButton{Text: otp},
						},
					},
				},
			}
		}
		var (
			msgID   int64
			sendErr error
		)
		backoff := 2 * time.Second
		for attempt := 0; attempt < 10; attempt++ {
			msgID, sendErr = w.app.SendPrimaryWithID(ctx, text, markup)
			if sendErr == nil {
				break
			}
			logf("WARN", "forward %s _id=%d attempt %d failed: %v", kind, m.ID, attempt+1, sendErr)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				if backoff < 30*time.Second {
					backoff *= 2
				}
			}
		}
		if sendErr != nil {
			logf("ERROR", "giving up forwarding %s _id=%d for now; will retry on next DB event", kind, m.ID)
			return
		}
		simLabel := w.simLabel(ctx, m.SubID)
		_ = w.app.state.Update(func(s *State) {
			if isRCS {
				if m.ID > s.LastRCSID {
					s.LastRCSID = m.ID
				}
			} else {
				if m.ID > s.LastSMSID {
					s.LastSMSID = m.ID
				}
			}
			s.MarkSMSFingerprint(fp, nowUnix)
			if msgID > 0 && rePhoneValid.MatchString(strings.TrimSpace(m.Address)) {
				s.PutReplyTarget(msgID, SMSReplyTarget{
					Address:  strings.TrimSpace(m.Address),
					SubID:    m.SubID,
					SimLabel: simLabel,
					SentAt:   time.Now().Unix(),
				})
			}
		})
		logf("INFO", "forwarded %s _id=%d from=%s sub=%d tg_msg=%d otp=%v", kind, m.ID, m.Address, m.SubID, msgID, otp != "")
	}
}

func (w *SMSWatcher) formatSMSHTML(ctx context.Context, deviceName string, m SMSMessage) (string, string) {
	sim := w.simLabel(ctx, m.SubID)
	ts := time.UnixMilli(m.DateMS).Format("15:04")
	otp := ExtractOTP(m.Body)

	icon := "📩"
	tag := ""
	if m.IsRCS {
		icon = "📨"
		tag = " · 5G消息"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s <b>%s</b> · %s%s · <code>%s</code>\n", icon, esc(m.Address), esc(sim), tag, esc(ts))
	if otp != "" {
		fmt.Fprintf(&b, "🔑 验证码：<code>%s</code>\n", esc(otp))
	}
	fmt.Fprintf(&b, "<blockquote>%s</blockquote>\n<i>引用本条消息可直接原号回信</i>", esc(m.Body))
	return b.String(), otp
}

func (w *SMSWatcher) ResolveSlotToSubID(ctx context.Context, slotNum int) (int, string, error) {
	sims := QuerySimList(ctx)
	if slotNum <= 0 {
		// Prefer first active SIM (or let SmsCtl ask getPreferredSmsSubscription)
		for _, s := range sims {
			if s.SlotIndex >= 0 {
				return 0, fmt.Sprintf("默认卡（SIM%d · %s）", s.SlotIndex+1, s.DisplayName), nil
			}
		}
		return 0, "默认卡", nil
	}
	targetIdx := slotNum - 1
	for _, s := range sims {
		if s.SlotIndex == targetIdx {
			return s.SubID, fmt.Sprintf("SIM%d · %s", slotNum, s.DisplayName), nil
		}
	}
	return 0, "", fmt.Errorf("未找到在位的 SIM%d 卡槽", slotNum)
}

func (w *SMSWatcher) SendSMS(ctx context.Context, slotNum int, destAddr, body string) (string, error) {
	subID, simDesc, err := w.ResolveSlotToSubID(ctx, slotNum)
	if err != nil {
		return "", err
	}
	return w.SendSMSBySubID(ctx, subID, simDesc, destAddr, body)
}

func (w *SMSWatcher) SendSMSBySubID(ctx context.Context, subID int, simDesc, destAddr, body string) (string, error) {
	destAddr = strings.TrimSpace(destAddr)
	body = strings.TrimSpace(body)
	if !rePhoneValid.MatchString(destAddr) {
		return "", fmt.Errorf("号码格式不合法：%s", destAddr)
	}
	if body == "" {
		return "", fmt.Errorf("短信内容不能为空")
	}
	if len([]rune(body)) > 500 {
		return "", fmt.Errorf("短信内容过长（最多 500 字）")
	}
	cleanDest := strings.ReplaceAll(strings.ReplaceAll(destAddr, " ", ""), "-", "")
	if simDesc == "" {
		simDesc = w.simLabel(ctx, subID)
	}

	outStr, err := w.runSmsCtl(ctx, 15*time.Second, "send", strconv.Itoa(subID), cleanDest, body)
	if err != nil {
		return simDesc, fmt.Errorf("%v (%s)", err, outStr)
	}
	if !strings.Contains(outStr, "SMS_SUBMITTED=ok") {
		return simDesc, fmt.Errorf("app_process 未返回成功回执 (output=%q)", outStr)
	}
	return fmt.Sprintf("%s (%s)", simDesc, outStr), nil
}
