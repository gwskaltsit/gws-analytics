// Package telegram wraps the Telegram Bot API: a thin transport, a notifier (login alerts), and
// a command bot for user management. Split out of internal/sda (the bot manages users/logins,
// which is the auth layer, not SDA). Depends only on internal/auth.
package telegram

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const apiBase = "https://api.telegram.org/bot"

// Transport is a shared thin Telegram Bot API client (one for both Bot and Notifier).
// It centralizes sending and redacting the bot token from error logs.
type Transport struct {
	token  string
	client *http.Client
}

// NewTransport creates a transport with the given timeout.
func NewTransport(token string, timeout time.Duration) *Transport {
	return &Transport{token: token, client: &http.Client{Timeout: timeout}}
}

// Send sends an HTML message. Errors are logged without PII (chat_id only).
// The text MUST already be HTML-safe at the caller (escape user-supplied data).
func (t *Transport) Send(chatID int64, html string) { t.SendMarkup(chatID, html, "") }

// SendMarkup is like Send but with reply_markup (inline keyboard / force_reply). "" = no markup.
func (t *Transport) SendMarkup(chatID int64, html, replyMarkup string) {
	vals := url.Values{
		"chat_id":    {fmt.Sprintf("%d", chatID)},
		"text":       {html},
		"parse_mode": {"HTML"},
	}
	if replyMarkup != "" {
		vals.Set("reply_markup", replyMarkup)
	}
	t.post("sendMessage", vals, chatID)
}

// EditText edits the text and keyboard of an existing message (e.g. to remove buttons after an action).
// replyMarkup "" → the keyboard is cleared.
func (t *Transport) EditText(chatID, messageID int64, html, replyMarkup string) {
	vals := url.Values{
		"chat_id":      {fmt.Sprintf("%d", chatID)},
		"message_id":   {fmt.Sprintf("%d", messageID)},
		"text":         {html},
		"parse_mode":   {"HTML"},
		"reply_markup": {replyMarkup}, // even when empty, clears old buttons (valid JSON set below)
	}
	if replyMarkup == "" {
		vals.Set("reply_markup", `{"inline_keyboard":[]}`)
	}
	t.post("editMessageText", vals, chatID)
}

// AnswerCallback dismisses the loading spinner on a pressed inline button (optional short toast).
func (t *Transport) AnswerCallback(callbackID, text string) {
	vals := url.Values{"callback_query_id": {callbackID}}
	if text != "" {
		vals.Set("text", text)
	}
	t.post("answerCallbackQuery", vals, 0)
}

func (t *Transport) post(method string, vals url.Values, chatID int64) {
	resp, err := t.client.PostForm(fmt.Sprintf("%s%s/%s", apiBase, t.token, method), vals)
	if err != nil {
		slog.Error("telegram: "+method+" error", "chat_id", chatID)
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		slog.Warn("telegram: "+method+" HTTP error", "status", resp.StatusCode, "chat_id", chatID)
	}
}

// forceReply is a reply_markup that makes the client open a reply field (entering a login without a command).
const forceReply = `{"force_reply":true,"input_field_placeholder":"login (3-32: a-z 0-9 _ -)"}`

type ikButton struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

// inlineKB builds the inline keyboard JSON from rows of buttons.
func inlineKB(rows ...[]ikButton) string {
	b, _ := json.Marshal(map[string]any{"inline_keyboard": rows})
	return string(b)
}

// Get performs a GET to an API method (query without a leading "?"); the token is redacted from errors.
func (t *Transport) Get(method, query string) ([]byte, error) {
	apiURL := fmt.Sprintf("%s%s/%s?%s", apiBase, t.token, method, query)
	resp, err := t.client.Get(apiURL)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %s", method, t.redact(err.Error()))
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 10<<20))
}

// redact removes the bot token from a string (url.Error from the http client carries the full URL with the token).
func (t *Transport) redact(msg string) string {
	if t.token == "" {
		return msg
	}
	return strings.ReplaceAll(msg, t.token, "<token>")
}

// escapeHTML escapes for Telegram HTML parse_mode (user-supplied data).
func escapeHTML(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}
