package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type TGClient struct {
	mu           sync.RWMutex
	token        string
	apiBase      string
	apiFallback  string
	useFallback  bool
	pollClient   *http.Client
	actionClient *http.Client
}

func loadAndroidCertPool() *x509.CertPool {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	caDirs := []string{
		"/apex/com.android.conscrypt/cacerts",
		"/system/etc/security/cacerts",
		"/data/misc/user/0/cacerts-added",
	}
	loaded := 0
	for _, dir := range caDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			pemBytes, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil || len(pemBytes) == 0 {
				continue
			}
			if pool.AppendCertsFromPEM(pemBytes) {
				loaded++
			}
		}
	}
	if loaded > 0 {
		logf("INFO", "loaded %d Android system CA certificates", loaded)
	}
	return pool
}

func NewTGClient(token, apiBase, apiFallback string) *TGClient {
	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSClientConfig: &tls.Config{
			RootCAs:    loadAndroidCertPool(),
			MinVersion: tls.VersionTLS12,
		},
		MaxIdleConns:          8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &TGClient{
		token:       token,
		apiBase:     strings.TrimRight(apiBase, "/"),
		apiFallback: strings.TrimRight(apiFallback, "/"),
		pollClient: &http.Client{
			Transport: transport,
			Timeout:   75 * time.Second,
		},
		actionClient: &http.Client{
			Transport: transport,
			Timeout:   20 * time.Second,
		},
	}
}

func (c *TGClient) UpdateConfig(token, apiBase, apiFallback string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token = token
	c.apiBase = strings.TrimRight(apiBase, "/")
	c.apiFallback = strings.TrimRight(apiFallback, "/")
	if c.apiFallback == "" {
		c.useFallback = false
	}
}

func (c *TGClient) endpoints(method string) []string {
	c.mu.RLock()
	token := c.token
	primary := c.apiBase
	fallback := c.apiFallback
	preferFallback := c.useFallback
	c.mu.RUnlock()

	if primary == "" {
		primary = "https://api.telegram.org"
	}
	pURL := fmt.Sprintf("%s/bot%s/%s", primary, token, method)
	if fallback == "" || fallback == primary {
		return []string{pURL}
	}
	fURL := fmt.Sprintf("%s/bot%s/%s", fallback, token, method)
	if preferFallback {
		return []string{fURL, pURL}
	}
	return []string{pURL, fURL}
}

type tgResp struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	ErrorCode   int             `json:"error_code"`
}

func (c *TGClient) sanitizeErr(err error) error {
	if err == nil {
		return nil
	}
	c.mu.RLock()
	tok := c.token
	c.mu.RUnlock()
	s := err.Error()
	if tok != "" {
		s = strings.ReplaceAll(s, tok, "<REDACTED>")
	}
	return fmt.Errorf("%s", s)
}

func (c *TGClient) call(ctx context.Context, client *http.Client, method string, payload any) (json.RawMessage, error) {
	var bodyBytes []byte
	if payload != nil {
		var err error
		bodyBytes, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
	} else {
		bodyBytes = []byte("{}")
	}

	urls := c.endpoints(method)
	var lastErr error
	for idx, u := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(bodyBytes))
		if err != nil {
			lastErr = c.sanitizeErr(err)
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = c.sanitizeErr(err)
			if len(urls) > 1 && idx == 0 {
				c.mu.Lock()
				c.useFallback = !c.useFallback
				c.mu.Unlock()
			}
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = c.sanitizeErr(readErr)
			continue
		}
		var tr tgResp
		if err := json.Unmarshal(raw, &tr); err != nil {
			lastErr = fmt.Errorf("HTTP %d invalid JSON: %v", resp.StatusCode, c.sanitizeErr(err))
			continue
		}
		if !tr.OK {
			return nil, fmt.Errorf("TG API error %d: %s", tr.ErrorCode, tr.Description)
		}
		return tr.Result, nil
	}
	return nil, lastErr
}

type TGUser struct {
	ID        int64  `json:"id"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
}

type TGChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type TGMessage struct {
	MessageID       int64      `json:"message_id"`
	MessageThreadID int64      `json:"message_thread_id"`
	From            TGUser     `json:"from"`
	Chat            TGChat     `json:"chat"`
	Date            int64      `json:"date"`
	Text            string     `json:"text"`
	ReplyToMessage  *TGMessage `json:"reply_to_message,omitempty"`
}

type TGCallbackQuery struct {
	ID      string     `json:"id"`
	From    TGUser     `json:"from"`
	Message *TGMessage `json:"message"`
	Data    string     `json:"data"`
}

type TGUpdate struct {
	UpdateID      int64            `json:"update_id"`
	Message       *TGMessage       `json:"message"`
	CallbackQuery *TGCallbackQuery `json:"callback_query"`
}

type CopyTextButton struct {
	Text string `json:"text"`
}

type InlineButton struct {
	Text         string          `json:"text"`
	CallbackData string          `json:"callback_data,omitempty"`
	CopyText     *CopyTextButton `json:"copy_text,omitempty"`
}

type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineButton `json:"inline_keyboard"`
}

type KeyboardButton struct {
	Text string `json:"text"`
}

type ReplyKeyboardMarkup struct {
	Keyboard              [][]KeyboardButton `json:"keyboard"`
	ResizeKeyboard        bool               `json:"resize_keyboard"`
	OneTimeKeyboard       bool               `json:"one_time_keyboard,omitempty"`
	IsPersistent          bool               `json:"is_persistent,omitempty"`
	InputFieldPlaceholder string             `json:"input_field_placeholder,omitempty"`
}

type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

func (c *TGClient) GetMe(ctx context.Context) (TGUser, error) {
	raw, err := c.call(ctx, c.actionClient, "getMe", nil)
	if err != nil {
		return TGUser{}, err
	}
	var u TGUser
	return u, json.Unmarshal(raw, &u)
}

func (c *TGClient) SetMyCommands(ctx context.Context, cmds []BotCommand) error {
	_, err := c.call(ctx, c.actionClient, "setMyCommands", map[string]any{
		"commands": cmds,
	})
	return err
}

func (c *TGClient) SetChatMenuButton(ctx context.Context, chatID int64) error {
	req := map[string]any{
		"menu_button": map[string]any{
			"type": "commands",
		},
	}
	if chatID != 0 {
		req["chat_id"] = chatID
	}
	_, err := c.call(ctx, c.actionClient, "setChatMenuButton", req)
	return err
}

func (c *TGClient) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]TGUpdate, error) {
	req := map[string]any{
		"offset":          offset,
		"timeout":         timeoutSec,
		"allowed_updates": []string{"message", "callback_query"},
	}
	client := c.pollClient
	if timeoutSec == 0 {
		client = c.actionClient
	}
	raw, err := c.call(ctx, client, "getUpdates", req)
	if err != nil {
		return nil, err
	}
	var ups []TGUpdate
	return ups, json.Unmarshal(raw, &ups)
}

func splitRunes(s string, maxRunes int) []string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return []string{s}
	}
	var chunks []string
	for len(r) > 0 {
		if len(r) <= maxRunes {
			chunks = append(chunks, string(r))
			break
		}
		cut := maxRunes
		for i := maxRunes - 1; i > maxRunes/2; i-- {
			if r[i] == '\n' {
				cut = i + 1
				break
			}
		}
		chunks = append(chunks, string(r[:cut]))
		r = r[cut:]
	}
	return chunks
}

func (c *TGClient) SendHTML(ctx context.Context, chatID, threadID int64, text string, markup any) (int64, error) {
	chunks := splitRunes(text, 3900)
	var lastMsgID int64
	for i, chunk := range chunks {
		req := map[string]any{
			"chat_id":                  chatID,
			"text":                     chunk,
			"parse_mode":               "HTML",
			"disable_web_page_preview": true,
		}
		if threadID > 0 {
			req["message_thread_id"] = threadID
		}
		if markup != nil && i == len(chunks)-1 {
			req["reply_markup"] = markup
		}
		raw, err := c.call(ctx, c.actionClient, "sendMessage", req)
		if err != nil {
			// Fallback to plain text if HTML tags were split across chunks
			delete(req, "parse_mode")
			raw, err = c.call(ctx, c.actionClient, "sendMessage", req)
			if err != nil {
				return lastMsgID, err
			}
		}
		var msg TGMessage
		if json.Unmarshal(raw, &msg) == nil {
			lastMsgID = msg.MessageID
		}
	}
	return lastMsgID, nil
}

func (c *TGClient) SendLocation(ctx context.Context, chatID, threadID int64, lat, lon, horizontalAcc float64) (int64, error) {
	req := map[string]any{
		"chat_id":   chatID,
		"latitude":  lat,
		"longitude": lon,
	}
	if horizontalAcc > 0 {
		if horizontalAcc > 1500 {
			horizontalAcc = 1500
		}
		req["horizontal_accuracy"] = horizontalAcc
	}
	if threadID > 0 {
		req["message_thread_id"] = threadID
	}
	raw, err := c.call(ctx, c.actionClient, "sendLocation", req)
	if err != nil {
		return 0, err
	}
	var msg TGMessage
	if json.Unmarshal(raw, &msg) == nil {
		return msg.MessageID, nil
	}
	return 0, nil
}

func (c *TGClient) EditHTML(ctx context.Context, chatID, msgID int64, text string, markup *InlineKeyboardMarkup) error {
	req := map[string]any{
		"chat_id":                  chatID,
		"message_id":               msgID,
		"text":                     text,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if markup != nil {
		req["reply_markup"] = markup
	}
	_, err := c.call(ctx, c.actionClient, "editMessageText", req)
	return err
}

func (c *TGClient) AnswerCallback(ctx context.Context, callbackID, text string, alert bool) error {
	req := map[string]any{
		"callback_query_id": callbackID,
		"text":              text,
		"show_alert":        alert,
	}
	_, err := c.call(ctx, c.actionClient, "answerCallbackQuery", req)
	return err
}

func esc(s string) string {
	return html.EscapeString(s)
}
