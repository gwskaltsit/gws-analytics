package telegram

import (
	"fmt"
	"time"

	"gws-prod/internal/auth"
)

// Notifier sends owner notifications (login alerts). No-op when the token is empty or the user has no tg_id.
type Notifier struct {
	t       *Transport
	enabled bool
}

// NewNotifier creates a notifier. An empty token makes it a no-op.
func NewNotifier(token string) *Notifier {
	return &Notifier{t: NewTransport(token, 10*time.Second), enabled: token != ""}
}

// SendLoginAlert notifies the owner when the API key is used on the site. The ip is escaped
// (XFF is potentially hostile) and the send is asynchronous.
func (n *Notifier) SendLoginAlert(user *auth.User, ip string) {
	if !n.enabled || user == nil || user.TelegramID == 0 {
		return
	}
	go n.t.Send(user.TelegramID, fmt.Sprintf("SDA key used from <code>%s</code>", escapeHTML(ip)))
}

// SendLoginApproval is a step-up check: login to GWS from a new IP. The user gets [It's me]/[Not me]
// buttons; the site login is blocked until they confirm. A second factor on top of the API key.
func (n *Notifier) SendLoginApproval(user *auth.User, ip, challengeID string) {
	if !n.enabled || user == nil || user.TelegramID == 0 {
		return
	}
	kb := inlineKB([]ikButton{
		{Text: "✅ It's me", Data: "login:approve:" + challengeID},
		{Text: "❌ Not me", Data: "login:deny:" + challengeID},
	})
	n.t.SendMarkup(user.TelegramID, fmt.Sprintf(
		"🔐 Login attempt to GWS from a new IP: <code>%s</code>\nWas this you?\n\n(if \"Not me\" — rotate your key: /newkey)",
		escapeHTML(ip)), kb)
}
