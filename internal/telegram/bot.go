package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gws-prod/internal/auth"
)

const (
	pendingCap = 1000               // max unregistered candidates kept in memory (anti-DoS)
	pendingTTL = 3 * 24 * time.Hour // how long an inactive pending entry is kept
)

// keyWarning is the mandatory note on ANY API key issuance (registration/rotation).
const keyWarning = "\n\n⚠️ <b>Copy the key to secure storage</b> and <b>delete this message</b> — the key is shown only once.\n" +
	"If you lose the key, access <b>cannot</b> be recovered (your data is encrypted with it)."

// Bot is the user-management command bot (long polling). Depends only on auth:
// UserManager (user CRUD) + StoreCoordinator (key rotation for /newkey + purge on removeuser).
type Bot struct {
	tr          *Transport
	adminChatID int64
	users       *auth.UserManager
	coord       *auth.StoreCoordinator
	challenges  *auth.LoginChallenges // step-up login confirmation

	stopChan     chan struct{}
	lastUpdateID atomic.Int64 // long-polling offset; atomic — written/read across the restart-goroutine boundary

	pendingMu sync.Mutex
	pending   map[int64]*pendingUser

	awaitMu    sync.Mutex
	awaitState map[int64]string // tgID → next expected text: "login" | "newkey" (force_reply)
}

// pendingUser is a registration candidate who messaged the bot.
type pendingUser struct {
	TgID        int64
	FirstName   string
	Username    string
	FirstSeen   time.Time
	LastSeen    time.Time
	Requested   bool      // tapped "Request access" (rather than just messaging the bot)
	RequestedAt time.Time // when the request was submitted (for expiry notification)
}

type tgUpdate struct {
	UpdateID      int64            `json:"update_id"`
	Message       *tgMessage       `json:"message,omitempty"`
	CallbackQuery *tgCallbackQuery `json:"callback_query,omitempty"`
}
type tgMessage struct {
	MessageID int64  `json:"message_id"`
	Chat      tgChat `json:"chat"`
	From      tgUser `json:"from"`
	Text      string `json:"text"`
}
type tgCallbackQuery struct {
	ID      string     `json:"id"`
	From    tgUser     `json:"from"`
	Message *tgMessage `json:"message,omitempty"` // the message the button was pressed on
	Data    string     `json:"data"`
}
type tgChat struct {
	ID int64 `json:"id"`
}
type tgUser struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
}
type tgGetUpdatesResp struct {
	OK     bool       `json:"ok"`
	Result []tgUpdate `json:"result"`
}

// NewBot creates the command bot. An empty token makes Start() a no-op.
func NewBot(token string, adminChatID int64, users *auth.UserManager, coord *auth.StoreCoordinator, challenges *auth.LoginChallenges) *Bot {
	return &Bot{
		tr:          NewTransport(token, 35*time.Second),
		adminChatID: adminChatID,
		users:       users,
		coord:       coord,
		challenges:  challenges,
		stopChan:    make(chan struct{}),
		pending:     make(map[int64]*pendingUser),
		awaitState:  make(map[int64]string),
	}
}

// Start launches polling in the background (no-op when the token is empty).
func (b *Bot) Start() {
	if b.tr.token == "" {
		slog.Info("telegram bot: no token, disabled")
		return
	}
	slog.Info("telegram bot: starting polling")
	go b.pollUpdatesWithRetry(0)
}

// Stop halts polling.
func (b *Bot) Stop() { close(b.stopChan) }

// StartEviction periodically purges stale pending entries (TTL). Stops with ctx.
func (b *Bot) StartEviction(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				b.evictStalePending()
			}
		}
	}()
}

func (b *Bot) evictStalePending() {
	cutoff := time.Now().Add(-pendingTTL)
	var expiredRequests []int64
	b.pendingMu.Lock()
	for id, p := range b.pending {
		if p.LastSeen.Before(cutoff) {
			if p.Requested {
				expiredRequests = append(expiredRequests, id) // notify outside the lock
			}
			delete(b.pending, id)
		}
	}
	b.pendingMu.Unlock()
	// Notify users about expired requests (outside the lock — network calls).
	for _, id := range expiredRequests {
		b.tr.Send(id, "⌛ Your access request expired without a response. Send /start to submit a new one.")
	}
}

func (b *Bot) pollUpdatesWithRetry(restartCount int) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("telegram bot: panic recovered", "err", r, "restart", restartCount, "stack", string(debug.Stack()))
			if restartCount >= 5 {
				slog.Error("telegram bot: too many panics, stopped")
				return
			}
			time.Sleep(time.Duration(5*(restartCount+1)) * time.Second)
			go b.pollUpdatesWithRetry(restartCount + 1)
		}
	}()

	for {
		select {
		case <-b.stopChan:
			slog.Info("telegram bot: polling stopped")
			return
		default:
			updates, err := b.getUpdates()
			if err != nil {
				slog.Error("telegram bot: getUpdates error", "err", err)
				time.Sleep(5 * time.Second)
				continue
			}
			for _, upd := range updates {
				b.handleUpdate(upd)
				// offset grows monotonically. Atomic — the auto-restart goroutine may read it.
				if next := upd.UpdateID + 1; next > b.lastUpdateID.Load() {
					b.lastUpdateID.Store(next)
				}
			}
		}
	}
}

// getUpdates does long polling (timeout=30). The offset is not persisted: after a restart the
// ~24h backlog may be reprocessed, but that's safe (AddUser dedupes, SetLogin is idempotent,
// /newkey is an informational command).
func (b *Bot) getUpdates() ([]tgUpdate, error) {
	query := fmt.Sprintf("offset=%d&timeout=30", b.lastUpdateID.Load())
	body, err := b.tr.Get("getUpdates", query)
	if err != nil {
		return nil, err
	}
	var result tgGetUpdatesResp
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("decode JSON: %w", err)
	}
	if !result.OK {
		return nil, fmt.Errorf("telegram API returned ok=false")
	}
	return result.Result, nil
}

func (b *Bot) handleUpdate(upd tgUpdate) {
	if upd.CallbackQuery != nil {
		b.handleCallback(upd.CallbackQuery)
		return
	}
	if upd.Message == nil || upd.Message.Text == "" {
		return
	}
	chatID := upd.Message.Chat.ID
	text := strings.TrimSpace(upd.Message.Text)

	// Unregistered user messaged the bot → record in pending (for admin /users).
	if b.users.FindByTelegramID(chatID) == nil {
		b.trackPending(chatID, upd.Message.From)
	}
	if strings.HasPrefix(text, "/") {
		b.handleCommand(chatID, text)
		return
	}
	// Not a command: if we're awaiting a reply from this user (force_reply after a button) — handle it.
	switch b.takeAwait(chatID) {
	case "login":
		b.applyLogin(chatID, text)
	case "newkey":
		b.applyNewKey(chatID, text)
	}
}

// --- await-state (force_reply input without a command: login / current key for rotation) ---
func (b *Bot) setAwait(tgID int64, kind string) {
	b.awaitMu.Lock()
	b.awaitState[tgID] = kind
	b.awaitMu.Unlock()
}
func (b *Bot) takeAwait(tgID int64) string {
	b.awaitMu.Lock()
	defer b.awaitMu.Unlock()
	kind := b.awaitState[tgID]
	if kind != "" {
		delete(b.awaitState, tgID)
	}
	return kind
}

// applyLogin sets the login (shared path for /setlogin and force_reply).
func (b *Bot) applyLogin(chatID int64, login string) {
	if b.users.FindByTelegramID(chatID) == nil {
		b.tr.Send(chatID, "Access denied. Contact admin to get registered.")
		return
	}
	if err := b.users.SetLogin(chatID, login); err != nil {
		b.setAwait(chatID, "login") // give another try — wait for a reply again
		b.tr.SendMarkup(chatID, "Error: "+escapeHTML(err.Error())+"\n\nSend the login again:", forceReply)
		return
	}
	shown := login
	if u := b.users.FindByTelegramID(chatID); u != nil {
		shown = u.Login
	}
	b.tr.Send(chatID, fmt.Sprintf("✅ Login set: <code>%s</code>\n\nYou can now sign in on the site with the Login + API Key form.", shown))
}

// handleCallback handles inline-button presses.
func (b *Bot) handleCallback(cb *tgCallbackQuery) {
	from := cb.From.ID
	data := cb.Data
	switch {
	case data == "req:new":
		b.cbRequestAccess(cb)
	case strings.HasPrefix(data, "req:accept:"):
		b.cbReviewRequest(cb, strings.TrimPrefix(data, "req:accept:"), true)
	case strings.HasPrefix(data, "req:decline:"):
		b.cbReviewRequest(cb, strings.TrimPrefix(data, "req:decline:"), false)
	case strings.HasPrefix(data, "login:approve:"):
		b.cbResolveLogin(cb, strings.TrimPrefix(data, "login:approve:"), true)
	case strings.HasPrefix(data, "login:deny:"):
		b.cbResolveLogin(cb, strings.TrimPrefix(data, "login:deny:"), false)
	case data == "setlogin":
		b.setAwait(from, "login")
		b.tr.AnswerCallback(cb.ID, "")
		b.tr.SendMarkup(from, "Reply to this message with your desired login (3-32: a-z 0-9 _ -):", forceReply)
	case data == "newkey:confirm":
		if b.users.FindByTelegramID(from) == nil {
			b.tr.AnswerCallback(cb.ID, "Access denied.")
			return
		}
		b.setAwait(from, "newkey")
		b.tr.AnswerCallback(cb.ID, "")
		b.editReviewMsg(cb, "⏳ awaiting current key")
		b.tr.SendMarkup(from, "To confirm rotation, <b>reply to this message with your CURRENT API key</b>.\nThe old key stops working on success; the new one is shown only once.", forceReply)
	case data == "newkey:cancel":
		b.takeAwait(from) // clear any pending await
		b.tr.AnswerCallback(cb.ID, "Cancelled.")
		b.editReviewMsg(cb, "Cancelled")
	case data == "panel:users":
		b.tr.AnswerCallback(cb.ID, "")
		b.cmdUsers(from)
	default:
		b.tr.AnswerCallback(cb.ID, "")
	}
}

// cbRequestAccess handles a user tapping "Request access". Anti-double, notifies the admin with buttons.
func (b *Bot) cbRequestAccess(cb *tgCallbackQuery) {
	uid := cb.From.ID
	if b.users.FindByTelegramID(uid) != nil {
		b.tr.AnswerCallback(cb.ID, "You're already registered.")
		return
	}
	already := b.markRequested(uid, cb.From)
	if already {
		b.tr.AnswerCallback(cb.ID, "Request already sent — please wait.")
		return
	}
	b.tr.AnswerCallback(cb.ID, "Request sent.")
	b.tr.Send(uid, "📨 Your access request was sent to the administrator. Please wait for approval.")
	// Notify the admin with buttons. With no configured adminChatID there's nowhere to send.
	if b.adminChatID == 0 {
		return
	}
	name := strings.TrimSpace(cb.From.FirstName)
	if name == "" {
		name = "(no name)"
	}
	un := ""
	if cb.From.Username != "" {
		un = " @" + cb.From.Username
	}
	msg := fmt.Sprintf("🔔 New access request:\n<a href=\"tg://user?id=%d\">%s</a>%s\nTG: <code>%d</code>",
		uid, escapeHTML(name), escapeHTML(un), uid)
	kb := inlineKB([]ikButton{
		{Text: "✅ Accept", Data: fmt.Sprintf("req:accept:%d", uid)},
		{Text: "❌ Decline", Data: fmt.Sprintf("req:decline:%d", uid)},
	})
	b.tr.SendMarkup(b.adminChatID, msg, kb)
}

// cbReviewRequest handles the admin accepting/declining a request. Authorized by role (not by button placement).
func (b *Bot) cbReviewRequest(cb *tgCallbackQuery, tgIDStr string, accept bool) {
	if !b.isAdmin(cb.From.ID) {
		b.tr.AnswerCallback(cb.ID, "Admin only.")
		return
	}
	tgID, err := strconv.ParseInt(tgIDStr, 10, 64)
	if err != nil {
		b.tr.AnswerCallback(cb.ID, "Bad request id.")
		return
	}
	// Anti-double: the request must still be in pending as requested.
	if !b.consumeRequest(tgID) {
		b.tr.AnswerCallback(cb.ID, "Request already handled.")
		b.editReviewMsg(cb, "handled earlier")
		return
	}

	if !accept {
		b.tr.AnswerCallback(cb.ID, "Declined.")
		b.editReviewMsg(cb, "❌ Declined")
		b.tr.Send(tgID, "❌ Your access request was declined by the administrator.")
		return
	}

	apiKey, err := b.users.AddUser(tgID, nil)
	if err != nil {
		b.tr.AnswerCallback(cb.ID, "Error: "+err.Error())
		return
	}
	b.tr.AnswerCallback(cb.ID, "Accepted.")
	b.editReviewMsg(cb, "✅ Accepted")
	kb := inlineKB([]ikButton{{Text: "✏️ Set login", Data: "setlogin"}})
	b.tr.SendMarkup(tgID, fmt.Sprintf(
		"✅ Access granted! Welcome to GWS Analytics.\n\n"+
			"Your API Key:\n<code>%s</code>"+keyWarning+"\n\n"+
			"Set a login for the site (button below or /setlogin &lt;name&gt;), then sign in: login + API key.",
		apiKey), kb)
}

// cbResolveLogin handles the user confirming/denying a login from a new IP (step-up). Resolve verifies
// the presser is the owner (cb.From.ID == the challenge's userTgID).
func (b *Bot) cbResolveLogin(cb *tgCallbackQuery, id string, approve bool) {
	if b.challenges == nil || !b.challenges.Resolve(id, cb.From.ID, approve) {
		b.tr.AnswerCallback(cb.ID, "Request expired or not yours.")
		b.editReviewMsg(cb, "⌛ request no longer valid")
		return
	}
	if approve {
		b.tr.AnswerCallback(cb.ID, "Login confirmed.")
		b.editReviewMsg(cb, "✅ Login confirmed")
	} else {
		b.tr.AnswerCallback(cb.ID, "Login denied.")
		b.editReviewMsg(cb, "❌ Login denied — rotate your key: /newkey")
	}
}

// editReviewMsg updates the admin's request message and removes its buttons.
func (b *Bot) editReviewMsg(cb *tgCallbackQuery, verdict string) {
	if cb.Message == nil {
		return
	}
	b.tr.EditText(cb.Message.Chat.ID, cb.Message.MessageID, cb.Message.Text+"\n\n"+verdict, "")
}

// trackPending adds/updates a candidate. Cap-guard: on overflow, evict the oldest.
func (b *Bot) trackPending(tgID int64, from tgUser) {
	b.pendingMu.Lock()
	defer b.pendingMu.Unlock()
	now := time.Now()
	if p, ok := b.pending[tgID]; ok {
		p.LastSeen = now
		if from.FirstName != "" {
			p.FirstName = from.FirstName
		}
		if from.Username != "" {
			p.Username = from.Username
		}
		return
	}
	if len(b.pending) >= pendingCap {
		b.evictOldestPendingLocked()
	}
	b.pending[tgID] = &pendingUser{TgID: tgID, FirstName: from.FirstName, Username: from.Username, FirstSeen: now, LastSeen: now}
}

// evictOldestPendingLocked evicts the entry with the oldest LastSeen (lock must be held).
func (b *Bot) evictOldestPendingLocked() {
	var oldestID int64
	var oldest time.Time
	first := true
	for id, p := range b.pending {
		if first || p.LastSeen.Before(oldest) {
			oldestID, oldest, first = id, p.LastSeen, false
		}
	}
	if !first {
		delete(b.pending, oldestID)
	}
}

func (b *Bot) clearPending(tgID int64) {
	b.pendingMu.Lock()
	delete(b.pending, tgID)
	b.pendingMu.Unlock()
}

// markRequested marks a request as "requested". Returns true if it was already requested (anti-double).
func (b *Bot) markRequested(tgID int64, from tgUser) bool {
	b.pendingMu.Lock()
	defer b.pendingMu.Unlock()
	now := time.Now()
	if p, ok := b.pending[tgID]; ok {
		if p.Requested {
			return true
		}
		p.Requested, p.RequestedAt, p.LastSeen = true, now, now
		if from.FirstName != "" {
			p.FirstName = from.FirstName
		}
		if from.Username != "" {
			p.Username = from.Username
		}
		return false
	}
	if len(b.pending) >= pendingCap {
		b.evictOldestPendingLocked()
	}
	b.pending[tgID] = &pendingUser{TgID: tgID, FirstName: from.FirstName, Username: from.Username, FirstSeen: now, LastSeen: now, Requested: true, RequestedAt: now}
	return false
}

// consumeRequest atomically takes a submitted request (accept/decline). false — absent/already handled.
func (b *Bot) consumeRequest(tgID int64) bool {
	b.pendingMu.Lock()
	defer b.pendingMu.Unlock()
	p, ok := b.pending[tgID]
	if !ok || !p.Requested {
		return false
	}
	delete(b.pending, tgID)
	return true
}

func (b *Bot) listPending() []pendingUser {
	b.pendingMu.Lock()
	defer b.pendingMu.Unlock()
	out := make([]pendingUser, 0, len(b.pending))
	for _, p := range b.pending {
		out = append(out, *p)
	}
	return out
}

func (b *Bot) handleCommand(chatID int64, text string) {
	parts := strings.Fields(text)
	if len(parts) == 0 {
		return
	}
	cmd, _, _ := strings.Cut(parts[0], "@") // strip @botname

	switch cmd {
	case "/start":
		b.cmdStart(chatID)
	case "/setlogin":
		b.cmdSetLogin(chatID, parts[1:])
	case "/newkey":
		b.cmdNewKey(chatID)
	case "/adduser":
		b.cmdAddUser(chatID, parts[1:])
	case "/removeuser":
		b.cmdRemoveUser(chatID, parts[1:])
	case "/promote":
		b.cmdSetRole(chatID, parts[1:], true)
	case "/demote":
		b.cmdSetRole(chatID, parts[1:], false)
	case "/users":
		b.cmdUsers(chatID)
	default:
		b.tr.Send(chatID, "Unknown command. Available: /start /setlogin /newkey")
	}
}

func (b *Bot) cmdStart(chatID int64) {
	user := b.users.FindByTelegramID(chatID)
	if user == nil {
		kb := inlineKB([]ikButton{{Text: "📝 Request access", Data: "req:new"}})
		b.tr.SendMarkup(chatID, fmt.Sprintf(
			"Hi! Your Chat ID: <code>%d</code>\n\nTo get access to GWS Analytics, submit a request and an administrator will approve it.", chatID), kb)
		return
	}
	msg := fmt.Sprintf("Welcome, <b>%s</b>!\n\n", escapeHTML(user.DisplayName()))
	if user.Login == "" {
		msg += "⚠ You haven't set a login for the site yet.\n\n"
	}
	msg += "Commands:\n/setlogin &lt;name&gt; — set/change login\n/newkey — rotate API key (with confirmation)"
	if user.IsAdmin() {
		msg += "\n\nAdmin:\n/adduser &lt;tg_id&gt;\n/removeuser &lt;tg_id&gt;\n/promote &lt;tg_id&gt; · /demote &lt;tg_id&gt;\n/users — list users + requests"
	}

	var rows [][]ikButton
	if user.Login == "" {
		rows = append(rows, []ikButton{{Text: "✏️ Set login", Data: "setlogin"}})
	}
	if user.IsAdmin() {
		rows = append(rows, []ikButton{{Text: "👥 Users and requests", Data: "panel:users"}})
	}
	if len(rows) > 0 {
		b.tr.SendMarkup(chatID, msg, inlineKB(rows...))
	} else {
		b.tr.Send(chatID, msg)
	}
}

func (b *Bot) cmdSetLogin(chatID int64, args []string) {
	if b.users.FindByTelegramID(chatID) == nil {
		b.tr.Send(chatID, "Access denied. Contact admin to get registered.")
		return
	}
	if len(args) < 1 {
		b.tr.Send(chatID, "Usage: <code>/setlogin &lt;name&gt;</code>\nFormat: 3-32 chars, letters/digits/_/-")
		return
	}
	b.applyLogin(chatID, args[0])
}

// cmdNewKey starts rotation: asks for confirmation via a button (no arguments).
// The actual regeneration requires the current key (data can't be re-encrypted without it, plus
// protection against a hijacked Telegram account) — the bot requests it via force_reply after confirmation.
func (b *Bot) cmdNewKey(chatID int64) {
	if b.users.FindByTelegramID(chatID) == nil {
		b.tr.Send(chatID, "Access denied.")
		return
	}
	kb := inlineKB([]ikButton{
		{Text: "🔁 Regenerate key", Data: "newkey:confirm"},
		{Text: "Cancel", Data: "newkey:cancel"},
	})
	b.tr.SendMarkup(chatID, "Regenerate the API key? The old one stops working and all data is re-encrypted with the new one.\n\nConfirmation requires your current key.", kb)
}

// applyNewKey performs rotation after confirmation: the force_reply text is the current key.
func (b *Bot) applyNewKey(chatID int64, currentKey string) {
	user := b.users.FindByTelegramID(chatID)
	if user == nil {
		b.tr.Send(chatID, "Access denied.")
		return
	}
	newKey, err := b.coord.RotateKey(user, strings.TrimSpace(currentKey))
	if err != nil {
		b.tr.Send(chatID, "Rotation failed: "+escapeHTML(err.Error())+"\n\nTry again: /newkey")
		return
	}
	b.tr.Send(chatID, fmt.Sprintf("🔑 Key regenerated! The old one no longer works.\n\nNew API Key:\n<code>%s</code>"+keyWarning, newKey))
}

func (b *Bot) cmdAddUser(chatID int64, args []string) {
	if !b.isAdmin(chatID) {
		b.tr.Send(chatID, "Admin only.")
		return
	}
	if len(args) < 1 {
		b.tr.Send(chatID, "Usage: <code>/adduser &lt;tg_id&gt;</code>")
		return
	}
	tgID, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		b.tr.Send(chatID, "Invalid telegram_id.")
		return
	}
	apiKey, err := b.users.AddUser(tgID, nil)
	if err != nil {
		b.tr.Send(chatID, fmt.Sprintf("Error: %s", escapeHTML(err.Error())))
		return
	}
	b.clearPending(tgID)
	b.tr.Send(chatID, fmt.Sprintf("User (TG: <code>%d</code>) added. They set their own login (button in their chat / /setlogin).", tgID))
	kb := inlineKB([]ikButton{{Text: "✏️ Set login", Data: "setlogin"}})
	b.tr.SendMarkup(tgID, fmt.Sprintf(
		"✅ You're registered in GWS Analytics!\n\n"+
			"Your API Key:\n<code>%s</code>"+keyWarning+"\n\n"+
			"Set a login (button below or /setlogin &lt;name&gt;), then sign in on the site: login + API key.",
		apiKey), kb)
}

func (b *Bot) cmdRemoveUser(chatID int64, args []string) {
	if !b.isAdmin(chatID) {
		b.tr.Send(chatID, "Admin only.")
		return
	}
	if len(args) < 1 {
		b.tr.Send(chatID, "Usage: /removeuser &lt;tg_id&gt;")
		return
	}
	tgID, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		b.tr.Send(chatID, "Invalid telegram_id.")
		return
	}
	storeID, err := b.users.RemoveUser(tgID)
	if err != nil {
		b.tr.Send(chatID, fmt.Sprintf("Error: %s", escapeHTML(err.Error())))
		return
	}
	b.coord.PurgeTenant(storeID) // trading + SDA + dek.enc (sessions expire on their own)
	b.tr.Send(chatID, fmt.Sprintf("User with TG ID <code>%d</code> removed.", tgID))
}

// cmdSetRole handles admin promote/demote. promote=true → admin, otherwise → user.
// Guard: you can't demote yourself or the configured bootstrap admin (protects against losing the last admin).
func (b *Bot) cmdSetRole(chatID int64, args []string, promote bool) {
	if !b.isAdmin(chatID) {
		b.tr.Send(chatID, "Admin only.")
		return
	}
	if len(args) < 1 {
		if promote {
			b.tr.Send(chatID, "Usage: <code>/promote &lt;tg_id&gt;</code>")
		} else {
			b.tr.Send(chatID, "Usage: <code>/demote &lt;tg_id&gt;</code>")
		}
		return
	}
	tgID, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		b.tr.Send(chatID, "Invalid telegram_id.")
		return
	}
	target := b.users.FindByTelegramID(tgID)
	if target == nil {
		b.tr.Send(chatID, "User not found — they must be registered first.")
		return
	}
	if !promote {
		if tgID == chatID || tgID == b.adminChatID {
			b.tr.Send(chatID, "Can't demote yourself or the bootstrap admin.")
			return
		}
	}
	role := auth.RoleUser
	if promote {
		role = auth.RoleAdmin
	}
	if err := b.users.SetRole(tgID, role); err != nil {
		b.tr.Send(chatID, "Error: "+escapeHTML(err.Error()))
		return
	}
	if promote {
		b.tr.Send(chatID, fmt.Sprintf("✅ <code>%d</code> promoted to administrator.", tgID))
		b.tr.Send(tgID, "👑 You've been granted administrator rights in GWS Analytics.")
	} else {
		b.tr.Send(chatID, fmt.Sprintf("✅ <code>%d</code> demoted from administrator.", tgID))
		b.tr.Send(tgID, "Your administrator rights have been revoked.")
	}
}

func (b *Bot) cmdUsers(chatID int64) {
	if !b.isAdmin(chatID) {
		b.tr.Send(chatID, "Admin only.")
		return
	}
	var sb strings.Builder

	users := b.users.ListUsers()
	fmt.Fprintf(&sb, "<b>Registered (%d):</b>\n\n", len(users))
	if len(users) == 0 {
		sb.WriteString("  (none)\n\n")
	}
	for i, u := range users {
		lastSeen := "never"
		if u.LastAccess > 0 {
			lastSeen = time.Unix(u.LastAccess, 0).Format("02.01 15:04")
		}
		loginInfo := ""
		if u.Login == "" {
			loginInfo = "  ⚠ no /setlogin yet\n"
		}
		fmt.Fprintf(&sb,
			"%d. <a href=\"tg://user?id=%d\">%s</a> [%s]\n   TG: <code>%d</code>\n%s   Last seen: %s\n\n",
			i+1, u.TelegramID, escapeHTML(u.DisplayName()), u.Role, u.TelegramID, loginInfo, lastSeen,
		)
	}

	b.tr.Send(chatID, sb.String())

	// Access requests — each as a separate message with Accept/Decline buttons (handy to handle
	// straight from the list if the notification was missed). Capped to avoid flooding.
	pending := b.listPending()
	var requests, casual []pendingUser
	for _, p := range pending {
		if p.Requested {
			requests = append(requests, p)
		} else {
			casual = append(casual, p)
		}
	}

	const maxReq = 20
	if len(requests) > 0 {
		b.tr.Send(chatID, fmt.Sprintf("<b>Access requests (%d):</b>", len(requests)))
		for i, p := range requests {
			if i >= maxReq {
				b.tr.Send(chatID, fmt.Sprintf("…%d more requests (handle the current ones).", len(requests)-maxReq))
				break
			}
			label := strings.TrimSpace(p.FirstName)
			if label == "" {
				label = "(no name)"
			}
			un := ""
			if p.Username != "" {
				un = " @" + p.Username
			}
			msg := fmt.Sprintf("<a href=\"tg://user?id=%d\">%s</a>%s\nTG: <code>%d</code>\nRequested: %s",
				p.TgID, escapeHTML(label), escapeHTML(un), p.TgID, p.RequestedAt.Format("02.01 15:04"))
			kb := inlineKB([]ikButton{
				{Text: "✅ Accept", Data: fmt.Sprintf("req:accept:%d", p.TgID)},
				{Text: "❌ Decline", Data: fmt.Sprintf("req:decline:%d", p.TgID)},
			})
			b.tr.SendMarkup(chatID, msg, kb)
		}
	}

	// People who just messaged the bot (no request) — brief, no buttons.
	if len(casual) > 0 {
		var cb strings.Builder
		fmt.Fprintf(&cb, "<b>Messaged the bot without a request (%d):</b>\n\n", len(casual))
		for i, p := range casual {
			if i >= 30 {
				break
			}
			un := ""
			if p.Username != "" {
				un = " @" + p.Username
			}
			fmt.Fprintf(&cb, "• <code>%d</code>%s\n", p.TgID, escapeHTML(un))
		}
		b.tr.Send(chatID, cb.String())
	}
}

// isAdmin authorizes admin commands by the user's role (multi-admin ready), with a fallback to
// the env-configured adminChatID (the bootstrap admin always passes, even if the role drifts).
func (b *Bot) isAdmin(chatID int64) bool {
	if chatID == b.adminChatID {
		return true
	}
	u := b.users.FindByTelegramID(chatID)
	return u != nil && u.IsAdmin()
}
