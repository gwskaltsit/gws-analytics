package sda

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

// MaFile is the Steam .maFile structure (exported from SDA).
type MaFile struct {
	SharedSecret   string `json:"shared_secret"`
	SerialNumber   string `json:"serial_number"`
	RevocationCode string `json:"revocation_code"`
	URI            string `json:"uri"`
	ServerTime     int64  `json:"server_time"`
	AccountName    string `json:"account_name"`
	TokenGID       string `json:"token_gid"`
	IdentitySecret string `json:"identity_secret"`
	Secret1        string `json:"secret_1"`
	Status         int    `json:"status"`
	DeviceID       string `json:"device_id"`
	FullyEnrolled  bool   `json:"fully_enrolled"`

	// Session data (may be present in the maFile).
	Session *MaFileSession `json:"Session,omitempty"`
}

// MaFileSession holds session info from a maFile.
type MaFileSession struct {
	SteamID      uint64 `json:"SteamID"`
	AccessToken  string `json:"AccessToken,omitempty"`
	RefreshToken string `json:"RefreshToken,omitempty"`
	SessionID    string `json:"SessionID,omitempty"`

	// Legacy fields (SDA 1.x).
	OAuthToken       string `json:"OAuthToken,omitempty"`
	SteamLogin       string `json:"SteamLogin,omitempty"`
	SteamLoginSecure string `json:"SteamLoginSecure,omitempty"`
	WebCookie        string `json:"WebCookie,omitempty"`
}

// Account is the runtime state of an account.
type Account struct {
	mu       sync.Mutex
	MaFile   MaFile `json:"ma_file"`
	Password string `json:"password,omitempty"`

	// Session state (runtime, not persisted).
	AccessToken string         `json:"-"`
	TokenExpiry int64          `json:"-"`
	Cookies     []*http.Cookie `json:"-"`
	SessionID   string         `json:"-"`
}

// SteamID returns the account's steam_id (thread-safe).
func (a *Account) SteamID() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.MaFile.Session != nil {
		return a.MaFile.Session.SteamID
	}
	return 0
}

// GetAccessToken returns the access token (thread-safe).
func (a *Account) GetAccessToken() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.AccessToken
}

// GetSessionID returns the session ID (thread-safe).
func (a *Account) GetSessionID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.SessionID
}

// IsSessionActive reports whether the access token is still valid (thread-safe).
func (a *Account) IsSessionActive() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.AccessToken != "" && time.Now().Unix() < a.TokenExpiry
}

// HasRefreshToken reports whether a refresh token is present (thread-safe).
func (a *Account) HasRefreshToken() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.MaFile.Session != nil && a.MaFile.Session.RefreshToken != ""
}

// GetPassword returns the password (thread-safe).
func (a *Account) GetPassword() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Password
}

// AccountStatus is the API response for the account list.
type AccountStatus struct {
	Name          string `json:"name"`
	SteamID       uint64 `json:"steam_id,string"`
	AuthCode      string `json:"auth_code"`
	TimeRemaining int64  `json:"time_remaining"`
	HasPassword   bool   `json:"has_password"`
	HasSession    bool   `json:"has_session"`
	SessionActive bool   `json:"session_active"`
}

// Confirmation is a Steam mobile confirmation.
type Confirmation struct {
	ID        string          `json:"id"`
	Nonce     string          `json:"nonce"`
	CreatorID string          `json:"creator_id"`
	Type      int             `json:"type"`
	TypeName  string          `json:"type_name"`
	Summary   json.RawMessage `json:"summary"`
	Icon      string          `json:"icon"`
	Creating  bool            `json:"creating"`
	Headline  string          `json:"headline"`
}

// SummaryText returns the summary as a string (Steam sends either string or []string).
func (c *Confirmation) SummaryText() string {
	if len(c.Summary) == 0 {
		return ""
	}
	// Try as a string.
	var s string
	if json.Unmarshal(c.Summary, &s) == nil {
		return s
	}
	// Try as an array of strings.
	var arr []string
	if json.Unmarshal(c.Summary, &arr) == nil {
		return strings.Join(arr, " — ")
	}
	return string(c.Summary)
}

// TradeOffer is a Steam trade offer.
type TradeOffer struct {
	TradeOfferID   string      `json:"tradeofferid"`
	PartnerID      uint64      `json:"partner_id"`
	PartnerName    string      `json:"partner_name"`
	PartnerAvatar  string      `json:"partner_avatar"`
	Message        string      `json:"message"`
	State          int         `json:"trade_offer_state"`
	ItemsToGive    []TradeItem `json:"items_to_give"`
	ItemsToReceive []TradeItem `json:"items_to_receive"`
	TimeCreated    int64       `json:"time_created"`
}

// TradeItem is an item within a trade.
type TradeItem struct {
	AppID      int    `json:"appid"`
	AssetID    string `json:"assetid"`
	ClassID    string `json:"classid"`
	Name       string `json:"name"`
	MarketName string `json:"market_name"`
	IconURL    string `json:"icon_url"`
}
