package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var reForwardedSender = regexp.MustCompile(`(?m)(?:发件人[：:]\s*|^(?:📩|📨)\s+)(\+?[0-9](?:[0-9 \-]{0,22}[0-9])?)\s*(?:$|·)`)

type pendingReboot struct {
	Nonce     string
	UserID    int64
	ExpiresAt time.Time
}

type pendingSMS struct {
	ChatID    int64
	ThreadID  int64
	UserID    int64
	ExpiresAt time.Time
}

type BotController struct {
	app           *App
	mu            sync.Mutex
	pendingReboot *pendingReboot
	pendingSMS    *pendingSMS
}

func NewBotController(app *App) *BotController {
	return &BotController{app: app}
}

func bottomKeyboardMarkup() *ReplyKeyboardMarkup {
	return &ReplyKeyboardMarkup{
		Keyboard: [][]KeyboardButton{
			{
				{Text: "📊 运行总览"},
				{Text: "📶 蜂窝信号"},
			},
			{
				{Text: "🔋 供电旁路"},
				{Text: "🌐 网络设备"},
			},
			{
				{Text: "📍 实时定位"},
				{Text: "💬 发短信"},
			},
			{
				{Text: "🧰 工具守护"},
				{Text: "🔄 重启手机"},
			},
		},
		ResizeKeyboard:        true,
		OneTimeKeyboard:       true,
		IsPersistent:          false,
		InputFieldPlaceholder: "点 ⊞ 打开快捷面板，或引用短信直接回信",
	}
}

func statusMenuMarkup() *InlineKeyboardMarkup {
	return &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineButton{
			{
				{Text: "📶 信号", CallbackData: "act:signal"},
				{Text: "🔋 供电", CallbackData: "act:power"},
				{Text: "🌐 网络", CallbackData: "act:net"},
			},
			{
				{Text: "🧰 工具", CallbackData: "act:tools"},
				{Text: "🔄 刷新", CallbackData: "act:status"},
			},
		},
	}
}

func markActive(label string, active bool) string {
	if active {
		return "✓ " + label
	}
	return label
}

func signalMenuMarkup(activeMode string) *InlineKeyboardMarkup {
	return &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineButton{
			{
				{Text: markActive("仅 4G", activeMode == "4g"), CallbackData: "rat:4g"},
				{Text: markActive("5G+4G 自动", activeMode == "5g4g"), CallbackData: "rat:5g4g"},
				{Text: markActive("仅 5G SA", activeMode == "5g"), CallbackData: "rat:5g"},
			},
			{
				{Text: "🔄 刷新", CallbackData: "act:signal"},
				{Text: "« 返回总览", CallbackData: "act:status"},
			},
		},
	}
}

func powerMenuMarkup(cfg Config, activePolicy string) *InlineKeyboardMarkup {
	isAuto := activePolicy == "" || activePolicy == "auto"
	return &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineButton{
			{
				{Text: markActive("强制旁路", activePolicy == "force_bypass"), CallbackData: "pwr:force_bypass"},
				{Text: markActive("强制充电", activePolicy == "force_charge"), CallbackData: "pwr:force_charge"},
				{Text: markActive(fmt.Sprintf("自动 %d-%d%%", cfg.BypassDisablePct, cfg.BypassEnablePct), isAuto), CallbackData: "pwr:auto"},
			},
			{
				{Text: "🔄 刷新", CallbackData: "act:power"},
				{Text: "« 返回总览", CallbackData: "act:status"},
			},
		},
	}
}

func netMenuMarkup() *InlineKeyboardMarkup {
	return &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineButton{
			{
				{Text: "📡 重拨数据", CallbackData: "net:redial"},
				{Text: "🔄 刷新", CallbackData: "act:net"},
				{Text: "« 返回总览", CallbackData: "act:status"},
			},
		},
	}
}

func toolsMenuMarkup() *InlineKeyboardMarkup {
	return &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineButton{
			{
				{Text: "🎬 重启 LanNAS", CallbackData: "tool:nas_restart"},
				{Text: "⏹ 停止 LanNAS", CallbackData: "tool:nas_stop"},
			},
			{
				{Text: "🔌 重启 ADB", CallbackData: "tool:adb_restart"},
				{Text: "📱 SIM 卡槽", CallbackData: "act:sim"},
			},
			{
				{Text: "🌙 熄屏", CallbackData: "tool:sleep"},
				{Text: "🔄 刷新", CallbackData: "act:tools"},
				{Text: "« 返回总览", CallbackData: "act:status"},
			},
		},
	}
}

func newNonce() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (bc *BotController) RegisterCommands(ctx context.Context) {
	cmds := []BotCommand{
		{Command: "status", Description: "综合体检（供电/温控/4G5G/网速/守护）"},
		{Command: "signal", Description: "实时 RSRP/RSRQ/SINR 与 4G/5G 切换"},
		{Command: "power", Description: "供电详情与 旁路/充电/自动 切换"},
		{Command: "net", Description: "公网 IPv6、实时网速、接入设备与重拨"},
		{Command: "loc", Description: "实时定位报点（TG 地图 + 高德/百度）"},
		{Command: "sms", Description: "远程发短信（或直接引用短信回信）"},
		{Command: "tools", Description: "LanNAS / ADB 5555 / SIM 卡槽 / 熄屏"},
		{Command: "reboot", Description: "安全重启手机（二次确认）"},
	}
	if err := bc.app.tg.SetMyCommands(ctx, cmds); err != nil {
		logf("WARN", "setMyCommands failed: %v", err)
	}
	if err := bc.app.tg.SetChatMenuButton(ctx, 0); err != nil {
		logf("WARN", "setChatMenuButton(default) failed: %v", err)
	}
	if cid := bc.app.GetConfig().ChatID; cid > 0 {
		if err := bc.app.tg.SetChatMenuButton(ctx, cid); err != nil {
			logf("WARN", "setChatMenuButton(chat) failed: %v", err)
		}
	}
}

func (bc *BotController) Run(ctx context.Context) {
	backoff := 2 * time.Second
	for {
		me, err := bc.app.tg.GetMe(ctx)
		if err == nil {
			logf("INFO", "Telegram Bot connected: @%s (id=%d)", me.Username, me.ID)
			bc.RegisterCommands(ctx)
			break
		}
		logf("WARN", "Telegram getMe failed (will retry in %s): %v", backoff, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
			if backoff < 30*time.Second {
				backoff *= 2
			}
		}
	}

	if bc.app.GetConfig().BootNotify {
		cfg := bc.app.GetConfig()
		power := ReadPowerSnapshotWithNode(cfg.BypassNode)
		radio := ReadRadioSnapshot(ctx)
		th := ReadThermalSnapshot()
		msg := fmt.Sprintf(
			"🟢 <b>%s 已上线</b>（TG Guard v2.5）\n<blockquote>%s · <b>%d%%</b> · %s\n📶 %s</blockquote>",
			esc(cfg.DeviceName), esc(power.ModeLabel()), power.Capacity, th.FormatCompactLine(), esc(radio.FormatCompactLine()),
		)
		_ = bc.app.SendPrimary(ctx, msg, bottomKeyboardMarkup())
	}

	offset := bc.app.state.Get().LastUpdateID
	backoff = 2 * time.Second

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		updates, err := bc.app.tg.GetUpdates(ctx, offset, 55)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logf("WARN", "getUpdates error: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				if backoff < 30*time.Second {
					backoff *= 2
				}
			}
			continue
		}
		backoff = 2 * time.Second

		for _, up := range updates {
			nextOffset := up.UpdateID + 1
			if nextOffset > offset {
				offset = nextOffset
				_ = bc.app.state.Update(func(s *State) {
					if nextOffset > s.LastUpdateID {
						s.LastUpdateID = nextOffset
					}
				})
			}
			bc.handleUpdate(ctx, up, offset)
		}
	}
}

func (bc *BotController) handleUpdate(ctx context.Context, up TGUpdate, committedOffset int64) {
	cfg := bc.app.GetConfig()

	if up.CallbackQuery != nil {
		cb := up.CallbackQuery
		if !cfg.IsUserAllowed(cb.From.ID) {
			return
		}
		bc.handleCallback(ctx, cb, committedOffset)
		return
	}

	if up.Message == nil {
		return
	}
	msg := up.Message
	if !cfg.IsUserAllowed(msg.From.ID) {
		return
	}
	if msg.Date > 0 && time.Since(time.Unix(msg.Date, 0)) > 5*time.Minute {
		logf("INFO", "ignoring stale message id=%d age=%s", msg.MessageID, time.Since(time.Unix(msg.Date, 0)).Round(time.Second))
		return
	}

	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return
	}

	chatID := msg.Chat.ID
	threadID := msg.MessageThreadID

	if msg.ReplyToMessage != nil && !strings.HasPrefix(text, "/") && !isBottomMenuButton(text) {
		if target, ok := bc.lookupReplyTarget(msg.ReplyToMessage); ok {
			bc.handleQuotedSMSReply(ctx, chatID, threadID, target, text)
			return
		}
	}

	bc.handleCommand(ctx, chatID, threadID, msg.From.ID, text)
}

func isBottomMenuButton(s string) bool {
	s = strings.TrimSpace(s)
	switch s {
	case "📊 运行总览", "📊 综合体检",
		"📶 蜂窝信号", "📶 4G/5G 信号",
		"🔋 供电旁路", "🔋 供电与旁路", "🔋 供电详情",
		"🌐 网络设备", "🌐 网络与设备", "🌐 网络与模块",
		"📍 实时定位",
		"💬 发短信", "💬 远程发短信",
		"🧰 工具守护", "🧰 工具控制",
		"📱 SIM 卡槽", "🔄 重启手机":
		return true
	}
	return false
}

func (bc *BotController) lookupReplyTarget(replied *TGMessage) (SMSReplyTarget, bool) {
	if replied == nil {
		return SMSReplyTarget{}, false
	}
	st := bc.app.state.Get()
	if st.ReplyMap != nil {
		if t, ok := st.ReplyMap[replied.MessageID]; ok && t.Address != "" {
			return t, true
		}
	}
	if m := reForwardedSender.FindStringSubmatch(replied.Text); len(m) >= 2 {
		addr := strings.TrimSpace(m[1])
		if rePhoneValid.MatchString(addr) {
			return SMSReplyTarget{Address: addr, SubID: 0}, true
		}
	}
	return SMSReplyTarget{}, false
}

func (bc *BotController) handleQuotedSMSReply(ctx context.Context, chatID, threadID int64, target SMSReplyTarget, body string) {
	cfg := bc.app.GetConfig()
	if !cfg.SMSSend {
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, "⛔ 配置文件中已关闭远程发短信（<code>sms_send: false</code>）。", nil)
		return
	}
	_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, fmt.Sprintf("↩️ 正在回信给 <code>%s</code>…", esc(target.Address)), nil)
	info, err := bc.app.sms.SendSMSBySubID(ctx, target.SubID, target.SimLabel, target.Address, body)
	if err != nil {
		logf("ERROR", "quoted SMS reply to %s failed: %v", target.Address, err)
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, fmt.Sprintf("❌ <b>回信发送失败</b>\n目标：<code>%s</code>\n原因：<code>%s</code>", esc(target.Address), esc(err.Error())), nil)
		return
	}
	logf("INFO", "quoted SMS reply submitted to %s (%s)", target.Address, info)
	_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, fmt.Sprintf(
		"✅ <b>回信已提交运营商发送</b>\n收件人：<code>%s</code>\n通道：%s\n内容：%s",
		esc(target.Address), esc(info), esc(body),
	), nil)
}

func (bc *BotController) sendLocationReport(ctx context.Context, chatID, threadID int64) {
	cfg := bc.app.GetConfig()
	loc := ReadLocationSnapshot(ctx, bc.app.dexPath)
	if !loc.Available {
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, "📍 暂未获取到有效位置（请确认系统定位与 Wi-Fi 已开启）。", bottomKeyboardMarkup())
		return
	}
	_, _ = bc.app.tg.SendLocation(ctx, chatID, threadID, loc.Lat, loc.Lon, loc.AccuracyM)
	_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, loc.FormatHTML(cfg.DeviceName), bottomKeyboardMarkup())
}

func (bc *BotController) handleCommand(ctx context.Context, chatID, threadID, userID int64, rawText string) {
	cfg := bc.app.GetConfig()
	fields := strings.Fields(rawText)
	if len(fields) == 0 {
		return
	}
	cmd := fields[0]
	if at := strings.IndexByte(cmd, '@'); at > 0 {
		cmd = cmd[:at]
	}
	cmdLower := strings.ToLower(cmd)
	rawTrim := strings.TrimSpace(rawText)
	isBottomBtn := isBottomMenuButton(rawTrim)

	if !strings.HasPrefix(cmdLower, "/") && !isBottomBtn && cmdLower != "取消" {
		bc.mu.Lock()
		ps := bc.pendingSMS
		inSMSMode := ps != nil && ps.UserID == userID && ps.ChatID == chatID && time.Now().Before(ps.ExpiresAt)
		if inSMSMode {
			bc.pendingSMS = nil
		}
		bc.mu.Unlock()
		if inSMSMode {
			bc.handleSendSMSArgs(ctx, chatID, threadID, rawText)
			return
		}
	} else {
		bc.mu.Lock()
		if bc.pendingSMS != nil && bc.pendingSMS.UserID == userID {
			bc.pendingSMS = nil
		}
		bc.mu.Unlock()
		if cmdLower == "取消" || cmdLower == "/cancel" {
			_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, "❎ 已取消当前操作。", bottomKeyboardMarkup())
			return
		}
	}

	switch {
	case cmdLower == "/start" || cmdLower == "/menu" || cmdLower == "菜单":
		st := bc.app.state.Get()
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, BuildStatusHTML(ctx, cfg, st.BypassMode, bc.app.netRate.Get()), statusMenuMarkup())

	case cmdLower == "/status" || cmdLower == "状态" || cmdLower == "体检" || rawTrim == "📊 运行总览" || rawTrim == "📊 综合体检":
		st := bc.app.state.Get()
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, BuildStatusHTML(ctx, cfg, st.BypassMode, bc.app.netRate.Get()), statusMenuMarkup())

	case cmdLower == "/signal" || cmdLower == "信号" || cmdLower == "4g" || cmdLower == "5g" || rawTrim == "📶 蜂窝信号" || rawTrim == "📶 4G/5G 信号":
		r := ReadRadioSnapshot(ctx)
		st := bc.app.state.Get()
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, r.FormatDetailWithPref(cfg.DeviceName, st.PreferredRadioMode), signalMenuMarkup(r.ActiveModeCode()))

	case cmdLower == "/power" || cmdLower == "供电" || cmdLower == "电量" || rawTrim == "🔋 供电旁路" || rawTrim == "🔋 供电与旁路" || rawTrim == "🔋 供电详情":
		st := bc.app.state.Get()
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, BuildPowerHTML(ctx, cfg, st.BypassMode), powerMenuMarkup(cfg, st.BypassMode))

	case cmdLower == "/net" || cmdLower == "网络" || rawTrim == "🌐 网络设备" || rawTrim == "🌐 网络与设备" || rawTrim == "🌐 网络与模块":
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, BuildNetHTML(ctx, cfg.DeviceName, bc.app.netRate.Get()), netMenuMarkup())

	case cmdLower == "/loc" || cmdLower == "定位" || cmdLower == "位置" || rawTrim == "📍 实时定位":
		bc.sendLocationReport(ctx, chatID, threadID)

	case cmdLower == "/tools" || cmdLower == "工具" || rawTrim == "🧰 工具守护" || rawTrim == "🧰 工具控制":
		st := bc.app.state.Get()
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, BuildToolsHTML(ctx, cfg, st.PreferredRadioMode), toolsMenuMarkup())

	case cmdLower == "/sim" || cmdLower == "卡槽" || rawTrim == "📱 SIM 卡槽":
		text := fmt.Sprintf("📱 <b>%s · SIM 卡槽</b>\n\n<blockquote>%s</blockquote>", esc(cfg.DeviceName), FormatSimInfoList(ctx))
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, text, toolsMenuMarkup())

	case rawTrim == "💬 发短信" || rawTrim == "💬 远程发短信":
		bc.startSMSPrompt(ctx, chatID, threadID, userID)

	case cmdLower == "/sms":
		bc.handleSendSMS(ctx, chatID, threadID, userID, rawText)

	case cmdLower == "/reboot" || cmdLower == "重启" || rawTrim == "🔄 重启手机":
		bc.askRebootConfirm(ctx, chatID, threadID, userID)

	default:
		if strings.HasPrefix(cmdLower, "/") {
			_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, "❓ 未识别的指令，发送 /menu 展开快捷面板。", nil)
		}
	}
}

func (bc *BotController) startSMSPrompt(ctx context.Context, chatID, threadID, userID int64) {
	cfg := bc.app.GetConfig()
	if !cfg.SMSSend {
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, "⛔ 配置文件中已关闭远程发短信（<code>sms_send: false</code>）。", nil)
		return
	}
	bc.mu.Lock()
	bc.pendingSMS = &pendingSMS{
		ChatID:    chatID,
		ThreadID:  threadID,
		UserID:    userID,
		ExpiresAt: time.Now().Add(60 * time.Second),
	}
	bc.mu.Unlock()
	markup := &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineButton{
			{{Text: "❌ 取消发送", CallbackData: "act:sms_cancel"}},
		},
	}
	usage := "💬 <b>已进入发短信模式（60 秒内有效）</b>\n直接发送 <code>号码 内容</code> 即可，无需再打 /sms：\n• 默认卡槽：<code>10010 CXLL</code>\n• 指定卡槽：<code>1 10010 CXLL</code>（1=SIM1, 2=SIM2）"
	_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, usage, markup)
}

func (bc *BotController) handleSendSMS(ctx context.Context, chatID, threadID, userID int64, rawText string) {
	cfg := bc.app.GetConfig()
	if !cfg.SMSSend {
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, "⛔ 配置文件中已关闭远程发短信（<code>sms_send: false</code>）。", nil)
		return
	}
	rest := strings.TrimSpace(strings.TrimPrefix(rawText, strings.Fields(rawText)[0]))
	if rest == "" {
		bc.startSMSPrompt(ctx, chatID, threadID, userID)
		return
	}
	bc.handleSendSMSArgs(ctx, chatID, threadID, rest)
}

func (bc *BotController) handleSendSMSArgs(ctx context.Context, chatID, threadID int64, rest string) {
	slotNum := 0
	var dest, body string

	firstTok, afterFirst, found := cutWhitespace(rest)
	if !found {
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, "❌ 缺少短信内容，示例：<code>/sms 10010 CXLL</code>", nil)
		return
	}
	if firstTok == "1" || firstTok == "2" {
		slotNum, _ = strconv.Atoi(firstTok)
		secondTok, afterSecond, found2 := cutWhitespace(afterFirst)
		if !found2 {
			_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, "❌ 缺少短信内容，示例：<code>/sms 1 10010 CXLL</code>", nil)
			return
		}
		dest = secondTok
		body = strings.TrimSpace(afterSecond)
	} else {
		dest = firstTok
		body = strings.TrimSpace(afterFirst)
	}

	_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, fmt.Sprintf("📤 正在通过本机发送短信到 <code>%s</code>…", esc(dest)), nil)

	info, err := bc.app.sms.SendSMS(ctx, slotNum, dest, body)
	if err != nil {
		logf("ERROR", "remote SMS to %s failed: %v", dest, err)
		_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, fmt.Sprintf("❌ <b>短信发送失败</b>\n目标：<code>%s</code>\n原因：<code>%s</code>", esc(dest), esc(err.Error())), nil)
		return
	}
	logf("INFO", "remote SMS submitted to %s (%s)", dest, info)
	_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, fmt.Sprintf(
		"✅ <b>短信已提交运营商发送</b>\n目标：<code>%s</code>\n通道：%s\n内容：%s",
		esc(dest), esc(info), esc(body),
	), nil)
}

func cutWhitespace(s string) (first, rest string, ok bool) {
	s = strings.TrimSpace(s)
	idx := strings.IndexAny(s, " \t\r\n")
	if idx < 0 {
		return s, "", false
	}
	return s[:idx], strings.TrimSpace(s[idx+1:]), true
}

func (bc *BotController) askRebootConfirm(ctx context.Context, chatID, threadID, userID int64) {
	cfg := bc.app.GetConfig()
	ttl := time.Duration(cfg.RebootConfirmSec) * time.Second
	if ttl < 10*time.Second {
		ttl = 30 * time.Second
	}
	nonce := newNonce()

	bc.mu.Lock()
	bc.pendingReboot = &pendingReboot{
		Nonce:     nonce,
		UserID:    userID,
		ExpiresAt: time.Now().Add(ttl),
	}
	bc.mu.Unlock()

	markup := &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineButton{
			{
				{Text: "✅ 确认重启", CallbackData: "reboot_ok:" + nonce},
				{Text: "❌ 取消", CallbackData: "reboot_cancel:" + nonce},
			},
		},
	}
	text := fmt.Sprintf(
		"⚠️ <b>[%s] 二次确认：确定要重启手机吗？</b>\n重启期间热点、网口共享和代理将短暂中断约 30~60 秒。\n请在 <b>%d 秒</b>内点击确认：",
		esc(cfg.DeviceName), int(ttl.Seconds()),
	)
	_, _ = bc.app.tg.SendHTML(ctx, chatID, threadID, text, markup)
}

func (bc *BotController) handleCallback(ctx context.Context, cb *TGCallbackQuery, committedOffset int64) {
	cfg := bc.app.GetConfig()
	if cb.Message == nil {
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "", false)
		return
	}
	chatID := cb.Message.Chat.ID
	msgID := cb.Message.MessageID

	switch {
	case cb.Data == "act:status":
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "已刷新总览", false)
		st := bc.app.state.Get()
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, BuildStatusHTML(ctx, cfg, st.BypassMode, bc.app.netRate.Get()), statusMenuMarkup())

	case cb.Data == "act:signal":
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "已刷新信号", false)
		r := ReadRadioSnapshot(ctx)
		st := bc.app.state.Get()
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, r.FormatDetailWithPref(cfg.DeviceName, st.PreferredRadioMode), signalMenuMarkup(r.ActiveModeCode()))

	case strings.HasPrefix(cb.Data, "rat:"):
		mode := strings.TrimPrefix(cb.Data, "rat:")
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "正在切换制式…", false)
		label, err := SetNetworkMode(ctx, mode)
		if err != nil {
			_ = bc.app.tg.EditHTML(ctx, chatID, msgID, fmt.Sprintf("❌ 切换制式失败：<code>%s</code>", esc(err.Error())), signalMenuMarkup(""))
			return
		}
		if norm := NormalizeRadioMode(mode); norm != "" {
			_ = bc.app.state.Update(func(s *State) {
				s.PreferredRadioMode = norm
			})
		}
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, fmt.Sprintf("⏳ 已下发 <b>%s</b>（重启自动保持），等待基带重注册约 4 秒…", esc(label)), signalMenuMarkup(mode))
		go func() {
			time.Sleep(4 * time.Second)
			rctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			r := ReadRadioSnapshot(rctx)
			st := bc.app.state.Get()
			_ = bc.app.tg.EditHTML(rctx, chatID, msgID, r.FormatDetailWithPref(cfg.DeviceName, st.PreferredRadioMode), signalMenuMarkup(r.ActiveModeCode()))
		}()

	case cb.Data == "act:power":
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "已刷新供电", false)
		st := bc.app.state.Get()
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, BuildPowerHTML(ctx, cfg, st.BypassMode), powerMenuMarkup(cfg, st.BypassMode))

	case strings.HasPrefix(cb.Data, "pwr:"):
		mode := strings.TrimPrefix(cb.Data, "pwr:")
		msg, err := bc.app.power.SetManualBypassMode(ctx, mode)
		if err != nil {
			_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "切换失败: "+err.Error(), true)
			return
		}
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, msg, false)
		time.Sleep(400 * time.Millisecond)
		st := bc.app.state.Get()
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, BuildPowerHTML(ctx, cfg, st.BypassMode), powerMenuMarkup(cfg, st.BypassMode))

	case cb.Data == "act:net":
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "已刷新网络", false)
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, BuildNetHTML(ctx, cfg.DeviceName, bc.app.netRate.Get()), netMenuMarkup())

	case cb.Data == "net:redial":
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "正在重拨数据（不断热点）…", false)
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, "📡 <b>正在重拨移动数据…</b>\n<i>热点与网口保持在线，约 6 秒后自动刷新。</i>", netMenuMarkup())
		go func() {
			rctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			_ = RedialMobileData(rctx)
			_ = bc.app.tg.EditHTML(rctx, chatID, msgID, BuildNetHTML(rctx, cfg.DeviceName, bc.app.netRate.Get()), netMenuMarkup())
		}()

	case cb.Data == "act:tools":
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "已刷新工具", false)
		st := bc.app.state.Get()
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, BuildToolsHTML(ctx, cfg, st.PreferredRadioMode), toolsMenuMarkup())

	case cb.Data == "tool:nas_restart":
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "正在重启 LanNAS…", false)
		out, err := ControlLanNAS(ctx, "restart")
		note := "✅ LanNAS 已重启"
		if err != nil {
			note = "❌ " + err.Error()
		} else if out != "" {
			note = "✅ " + out
		}
		st := bc.app.state.Get()
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, esc(note)+"\n\n"+BuildToolsHTML(ctx, cfg, st.PreferredRadioMode), toolsMenuMarkup())

	case cb.Data == "tool:nas_stop":
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "正在停止 LanNAS…", false)
		_, err := ControlLanNAS(ctx, "stop")
		note := "⏹ LanNAS 已停止"
		if err != nil {
			note = "❌ " + err.Error()
		}
		st := bc.app.state.Get()
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, esc(note)+"\n\n"+BuildToolsHTML(ctx, cfg, st.PreferredRadioMode), toolsMenuMarkup())

	case cb.Data == "tool:adb_restart":
		port := cfg.AutoADBTCPPort
		if port <= 0 {
			port = 5555
		}
		_, msg := bc.app.guard.EnsureADBTCP(ctx, port, true)
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, msg, false)
		st := bc.app.state.Get()
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, "✅ "+esc(msg)+"\n\n"+BuildToolsHTML(ctx, cfg, st.PreferredRadioMode), toolsMenuMarkup())

	case cb.Data == "tool:sleep":
		bc.app.guard.SleepScreenNow(ctx)
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "🌙 已发送熄屏指令", false)

	case cb.Data == "act:sim":
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "已刷新 SIM 卡槽", false)
		text := fmt.Sprintf("📱 <b>%s · SIM 卡槽</b>\n\n<blockquote>%s</blockquote>", esc(cfg.DeviceName), FormatSimInfoList(ctx))
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, text, toolsMenuMarkup())

	case cb.Data == "act:sms_cancel":
		bc.mu.Lock()
		if bc.pendingSMS != nil && bc.pendingSMS.UserID == cb.From.ID {
			bc.pendingSMS = nil
		}
		bc.mu.Unlock()
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "已取消发短信", false)
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, "❎ 已取消发短信。", nil)

	case strings.HasPrefix(cb.Data, "reboot_cancel:"):
		nonce := strings.TrimPrefix(cb.Data, "reboot_cancel:")
		bc.mu.Lock()
		if bc.pendingReboot != nil && bc.pendingReboot.Nonce == nonce {
			bc.pendingReboot = nil
		}
		bc.mu.Unlock()
		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "已取消重启", false)
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, "❎ 已取消重启操作。", nil)

	case strings.HasPrefix(cb.Data, "reboot_ok:"):
		nonce := strings.TrimPrefix(cb.Data, "reboot_ok:")
		bc.mu.Lock()
		pr := bc.pendingReboot
		valid := pr != nil && pr.Nonce == nonce && pr.UserID == cb.From.ID && time.Now().Before(pr.ExpiresAt)
		if valid {
			bc.pendingReboot = nil
		}
		bc.mu.Unlock()

		if !valid {
			_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "确认已过期，请重新发送 /reboot", true)
			_ = bc.app.tg.EditHTML(ctx, chatID, msgID, "⌛ 重启确认已过期，已自动取消。", nil)
			return
		}

		_ = bc.app.tg.AnswerCallback(ctx, cb.ID, "已确认，正在重启…", false)
		_ = bc.app.tg.EditHTML(ctx, chatID, msgID, fmt.Sprintf("🔄 <b>[%s] 已二次确认，正在安全重启…</b>\n重启完成后上线会自动发消息通知。", esc(cfg.DeviceName)), nil)
		logf("WARN", "confirmed reboot requested by uid=%d; acknowledging offset=%d before reboot", cb.From.ID, committedOffset)

		ackCtx, ackCancel := context.WithTimeout(context.Background(), 4*time.Second)
		_, _ = bc.app.tg.GetUpdates(ackCtx, committedOffset, 0)
		ackCancel()

		_ = exec.Command("/system/bin/sync").Run()
		time.Sleep(500 * time.Millisecond)
		if err := exec.Command("/system/bin/reboot").Run(); err != nil {
			_ = exec.Command("/system/bin/svc", "power", "reboot").Run()
		}
	}
}
