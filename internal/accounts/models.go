package accounts

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"gws-prod/internal/platforms"
)

// Platform is a trading platform.
type Platform string

const (
	PlatformCSFloat Platform = "csfloat"
	PlatformDMarket Platform = "dmarket"
	PlatformCSMoney Platform = "csmoney"
	PlatformBuff163 Platform = "buff163"
	PlatformYouPin  Platform = "youpin"
)

// ValidPlatforms lists the supported platforms.
var ValidPlatforms = map[Platform]bool{
	PlatformCSFloat: true,
	PlatformDMarket: true,
	PlatformCSMoney: true,
	PlatformBuff163: true,
	PlatformYouPin:  true,
}

// TradingAccount is a trading account (a multi-platform profile).
type TradingAccount struct {
	ID         string           `json:"id"`
	Name       string           `json:"name"`
	Proxy      string           `json:"proxy,omitempty"`
	Platforms  MultiCredentials `json:"platforms"`
	CreatedAt  time.Time        `json:"created_at"`
	LastSync   *time.Time       `json:"last_sync,omitempty"`
	TradeCount int              `json:"trade_count,omitempty"`
	// Health — per-instance credential status (key is the instance ID)
	Health map[string]PlatformHealth `json:"health,omitempty"`
	// SyncConfig — sync parameters (depth/range/enabled per platform)
	SyncConfig *SyncConfig `json:"sync_config,omitempty"`
}

// PlatformSyncConfig holds the sync settings for a single platform.
type PlatformSyncConfig struct {
	Enabled    *bool  `json:"enabled,omitempty"`     // nil → enabled
	Days       *int   `json:"days,omitempty"`        // nil → DefaultDays
	From       string `json:"from,omitempty"`        // "2006-01-02", optional (explicit window)
	To         string `json:"to,omitempty"`          // "2006-01-02", optional (upper bound)
	FullResync bool   `json:"full_resync,omitempty"` // ignore last_sync, pull the full depth
}

// SyncConfig holds an account's sync parameters.
type SyncConfig struct {
	DefaultDays int                           `json:"default_days,omitempty"` // 0 → fallback (60)
	Platforms   map[string]PlatformSyncConfig `json:"platforms,omitempty"`    // key: csfloat/dmarket/csmoney
}

// ResolveSync computes the sync window for a platform.
//
//	enabled=false → skip the platform.
//	from — lower bound (how far back to pull).
//	to   — upper bound (zero = no upper limit).
//
// fallbackDays is the default depth when neither a per-platform value nor DefaultDays is set.
func (a *TradingAccount) ResolveSync(platform string, lastSync *time.Time, fallbackDays int) (enabled bool, from time.Time, to time.Time) {
	return a.ResolveSyncFor(platform, nil, lastSync, fallbackDays)
}

// ResolveSyncFor is like ResolveSync but with a per-instance depth override (instDays).
// Depth priority: instDays > pc.Days > DefaultDays > fallbackDays.
// instDays=nil → behaves identically to ResolveSync (platform level).
func (a *TradingAccount) ResolveSyncFor(platform string, instDays *int, lastSync *time.Time, fallbackDays int) (enabled bool, from time.Time, to time.Time) {
	var pc PlatformSyncConfig
	if a.SyncConfig != nil {
		if p, ok := a.SyncConfig.Platforms[platform]; ok {
			pc = p
		}
	}

	if pc.Enabled != nil && !*pc.Enabled {
		return false, time.Time{}, time.Time{}
	}

	// Upper bound (include the whole To day)
	if pc.To != "" {
		if t, err := time.Parse("2006-01-02", pc.To); err == nil {
			to = t.Add(24*time.Hour - time.Nanosecond)
		}
	}

	// An explicit range start ignores last_sync and depth
	if pc.From != "" {
		if t, err := time.Parse("2006-01-02", pc.From); err == nil {
			return true, t, to
		}
	}

	// Depth: instDays > per-platform Days > DefaultDays > fallback
	days := fallbackDays
	if a.SyncConfig != nil && a.SyncConfig.DefaultDays > 0 {
		days = a.SyncConfig.DefaultDays
	}
	if pc.Days != nil && *pc.Days > 0 {
		days = *pc.Days
	}
	if instDays != nil && *instDays > 0 {
		days = *instDays
	}
	base := time.Now().Add(-time.Duration(days) * 24 * time.Hour)

	if pc.FullResync || lastSync == nil {
		return true, base, to
	}
	return true, *lastSync, to
}

// PlatformHealth is the result of the last credential check for an instance (live test or sync).
type PlatformHealth struct {
	OK        bool      `json:"ok"`
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// A credential instance's Mode — where the platform data comes from.
const (
	// ModeServer — the server reaches the platform itself using the stored cookie/key (+proxy).
	// Default for backward compatibility (empty Mode == server).
	ModeServer = "server"
	// ModeLive — data is delivered by the browser extension from the user's live session;
	// secrets (cookie/proxy) are NOT stored on the server, binding is via Identity.
	ModeLive = "live"
)

// BoundIdentity is the platform identity a live instance is bound to.
// The anchor is SteamID (universal across all Steam-linked platforms).
// PlatformUserID is the platform's native id when it's cheap to obtain (preferred during resolution).
type BoundIdentity struct {
	SteamID        string    `json:"steam_id,omitempty"`
	PlatformUserID string    `json:"platform_user_id,omitempty"`
	Nickname       string    `json:"nickname,omitempty"`
	Avatar         string    `json:"avatar,omitempty"` // avatar URL (steam/marketplace), captured during sync
	InitializedAt  time.Time `json:"initialized_at,omitzero"`
}

// Key is a stable key for resolving an account by identity.
// The native id takes precedence over steam_id; an empty key means identity isn't set.
func (b *BoundIdentity) Key() string {
	if b == nil {
		return ""
	}
	if b.PlatformUserID != "" {
		return "uid:" + b.PlatformUserID
	}
	if b.SteamID != "" {
		return "steam:" + b.SteamID
	}
	return ""
}

// Sanitize normalizes an identity from an UNTRUSTED source (a marketplace response delivered
// by the extension): it clears a malformed steam_id and truncates the nickname. Call it at the
// entry of import handlers BEFORE resolving the account (defense-in-depth over client validation).
func (b *BoundIdentity) Sanitize() {
	if b == nil {
		return
	}
	if b.SteamID != "" && !isValidSteamID64(b.SteamID) {
		b.SteamID = ""
	}
	if len(b.Nickname) > 64 {
		b.Nickname = b.Nickname[:64]
	}
}

func isValidSteamID64(s string) bool {
	if len(s) != 17 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// CredMeta holds the fields common to every credential instance.
// ID — a stable identifier (keep-semantics on edit, health key).
// Label — an optional instance name ("main", "alt").
type CredMeta struct {
	ID    string `json:"id,omitempty"`
	Label string `json:"label,omitempty"`
	// TokenID — id_hash of the import token a live instance syncs through (stable reference).
	// The UI resolves the token's current name from it on the fly. Empty for server instances.
	TokenID string `json:"token_id,omitempty"`
	// Proxy — overrides the account proxy for this instance (optional)
	Proxy string `json:"proxy,omitempty"`
	// Mode — "server" (default) or "live" (synced via the extension, no server-side secrets)
	Mode string `json:"mode,omitempty"`
	// Identity — the platform identity of a live instance (steam_id/native id), bot-owned
	Identity *BoundIdentity `json:"identity,omitempty"`
	// LastSyncAt — when THIS instance last synced successfully (server or live import)
	LastSyncAt *time.Time `json:"last_sync_at,omitempty"`
	// SyncDays — sync depth for THIS specific instance (days back). nil → fall back to the
	// platform/default/global value (see ResolveSyncFor). Highest priority.
	SyncDays *int `json:"sync_days,omitempty"`
}

// ResolveProxy returns the instance proxy, or the account proxy as a fallback.
func (c CredMeta) ResolveProxy(accountProxy string) string {
	if c.Proxy != "" {
		return c.Proxy
	}
	return accountProxy
}

// IsLive reports whether the instance syncs via the extension (no server-side secrets).
func (c CredMeta) IsLive() bool { return c.Mode == ModeLive }

// CSFloatCredentials holds CSFloat credentials (API key).
type CSFloatCredentials struct {
	CredMeta
	APIKey string `json:"api_key"`
}

// DMarketCredentials holds DMarket credentials (ED25519 keys).
type DMarketCredentials struct {
	CredMeta
	PublicKey  string `json:"public_key"`
	PrivateKey string `json:"private_key"`
}

// CSMoneyCredentials holds CS.Money credentials (cookie-based).
type CSMoneyCredentials struct {
	CredMeta
	Cookie    string `json:"cookie"`
	UserAgent string `json:"user_agent"`
}

// Buff163Credentials holds Buff163 credentials (cookie-based).
type Buff163Credentials struct {
	CredMeta
	Cookie string `json:"cookie"`
}

// YouPinCredentials — youpin898 (悠悠有品). Live-only: synced only via the extension,
// no server-side secrets (uu_token) — binding is via Identity (steam_id/native user id).
type YouPinCredentials struct {
	CredMeta
}

func (c *CSFloatCredentials) credID() string     { return c.ID }
func (c *CSFloatCredentials) isEmpty() bool      { return c.APIKey == "" }
func (c *CSFloatCredentials) getMeta() CredMeta  { return c.CredMeta }
func (c *CSFloatCredentials) setMeta(m CredMeta) { c.CredMeta = m }

func (c *DMarketCredentials) credID() string     { return c.ID }
func (c *DMarketCredentials) isEmpty() bool      { return c.PublicKey == "" && c.PrivateKey == "" }
func (c *DMarketCredentials) getMeta() CredMeta  { return c.CredMeta }
func (c *DMarketCredentials) setMeta(m CredMeta) { c.CredMeta = m }

func (c *CSMoneyCredentials) credID() string     { return c.ID }
func (c *CSMoneyCredentials) isEmpty() bool      { return c.Cookie == "" }
func (c *CSMoneyCredentials) getMeta() CredMeta  { return c.CredMeta }
func (c *CSMoneyCredentials) setMeta(m CredMeta) { c.CredMeta = m }

func (c *Buff163Credentials) credID() string     { return c.ID }
func (c *Buff163Credentials) isEmpty() bool      { return c.Cookie == "" }
func (c *Buff163Credentials) getMeta() CredMeta  { return c.CredMeta }
func (c *Buff163Credentials) setMeta(m CredMeta) { c.CredMeta = m }

// isEmpty is always true: a youpin live instance carries no secret and is created only via
// ResolveLiveAccount. In resolveList it's always the keep path (clone from stored), never set.
func (c *YouPinCredentials) credID() string     { return c.ID }
func (c *YouPinCredentials) isEmpty() bool      { return true }
func (c *YouPinCredentials) getMeta() CredMeta  { return c.CredMeta }
func (c *YouPinCredentials) setMeta(m CredMeta) { c.CredMeta = m }

// MultiCredentials holds credentials for all platforms. Each platform can have
// several instances (different keys/cookies of one logical account).
type MultiCredentials struct {
	CSFloat []*CSFloatCredentials `json:"csfloat,omitempty"`
	DMarket []*DMarketCredentials `json:"dmarket,omitempty"`
	CSMoney []*CSMoneyCredentials `json:"csmoney,omitempty"`
	Buff163 []*Buff163Credentials `json:"buff163,omitempty"`
	YouPin  []*YouPinCredentials  `json:"youpin,omitempty"`
}

// UnmarshalJSON accepts both the new format (array) and the legacy one (single object).
func (mc *MultiCredentials) UnmarshalJSON(data []byte) error {
	var raw struct {
		CSFloat json.RawMessage `json:"csfloat"`
		DMarket json.RawMessage `json:"dmarket"`
		CSMoney json.RawMessage `json:"csmoney"`
		Buff163 json.RawMessage `json:"buff163"`
		YouPin  json.RawMessage `json:"youpin"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	var err error
	if mc.CSFloat, err = parseCredList[CSFloatCredentials](raw.CSFloat); err != nil {
		return err
	}
	if mc.DMarket, err = parseCredList[DMarketCredentials](raw.DMarket); err != nil {
		return err
	}
	if mc.CSMoney, err = parseCredList[CSMoneyCredentials](raw.CSMoney); err != nil {
		return err
	}
	if mc.Buff163, err = parseCredList[Buff163Credentials](raw.Buff163); err != nil {
		return err
	}
	if mc.YouPin, err = parseCredList[YouPinCredentials](raw.YouPin); err != nil {
		return err
	}
	return nil
}

// parseCredList — array or legacy single object → slice
func parseCredList[T any](raw json.RawMessage) ([]*T, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var list []*T
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, nil
	}
	var single T
	if err := json.Unmarshal(raw, &single); err != nil {
		return nil, err
	}
	return []*T{&single}, nil
}

// ActivePlatforms returns the platforms that have at least one instance.
func (mc *MultiCredentials) ActivePlatforms() []string {
	var platforms []string
	if len(mc.CSFloat) > 0 {
		platforms = append(platforms, string(PlatformCSFloat))
	}
	if len(mc.DMarket) > 0 {
		platforms = append(platforms, string(PlatformDMarket))
	}
	if len(mc.CSMoney) > 0 {
		platforms = append(platforms, string(PlatformCSMoney))
	}
	if len(mc.Buff163) > 0 {
		platforms = append(platforms, string(PlatformBuff163))
	}
	if len(mc.YouPin) > 0 {
		platforms = append(platforms, string(PlatformYouPin))
	}
	return platforms
}

// HasAny reports whether at least one platform is configured.
func (mc *MultiCredentials) HasAny() bool {
	return len(mc.CSFloat) > 0 || len(mc.DMarket) > 0 || len(mc.CSMoney) > 0 || len(mc.Buff163) > 0 || len(mc.YouPin) > 0
}

// HasServerSynced reports whether any platform syncs server-side (and thus needs a proxy).
func (mc *MultiCredentials) HasServerSynced() bool {
	return len(mc.CSFloat) > 0 || len(mc.DMarket) > 0 || len(mc.CSMoney) > 0
}

// HasLive reports whether any platform has at least one live instance (synced via the extension).
func (mc *MultiCredentials) HasLive() bool {
	for _, m := range mc.CSFloat {
		if m.IsLive() {
			return true
		}
	}
	for _, m := range mc.DMarket {
		if m.IsLive() {
			return true
		}
	}
	for _, m := range mc.CSMoney {
		if m.IsLive() {
			return true
		}
	}
	for _, m := range mc.Buff163 {
		if m.IsLive() {
			return true
		}
	}
	for _, m := range mc.YouPin {
		if m.IsLive() {
			return true
		}
	}
	return false
}

// EnsureIDs assigns an ID to every instance that doesn't have one.
func (mc *MultiCredentials) EnsureIDs() {
	for _, c := range mc.CSFloat {
		if c.ID == "" {
			c.ID = newInstanceID()
		}
	}
	for _, c := range mc.DMarket {
		if c.ID == "" {
			c.ID = newInstanceID()
		}
	}
	for _, c := range mc.CSMoney {
		if c.ID == "" {
			c.ID = newInstanceID()
		}
	}
	for _, c := range mc.Buff163 {
		if c.ID == "" {
			c.ID = newInstanceID()
		}
	}
	for _, c := range mc.YouPin {
		if c.ID == "" {
			c.ID = newInstanceID()
		}
	}
}

// InstanceIDs returns every instance ID across all platforms.
func (mc *MultiCredentials) InstanceIDs() []string {
	var ids []string
	for _, c := range mc.CSFloat {
		ids = append(ids, c.ID)
	}
	for _, c := range mc.DMarket {
		ids = append(ids, c.ID)
	}
	for _, c := range mc.CSMoney {
		ids = append(ids, c.ID)
	}
	for _, c := range mc.Buff163 {
		ids = append(ids, c.ID)
	}
	for _, c := range mc.YouPin {
		ids = append(ids, c.ID)
	}
	return ids
}

func newInstanceID() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// credInstance is the common contract a credential instance exposes to the resolve logic.
type credInstance interface {
	credID() string
	isEmpty() bool
	getMeta() CredMeta
	setMeta(CredMeta)
}

// resolveList implements keep-semantics on update:
//   - instance with an ID and empty fields → use the stored credentials (clone), but take label/proxy from the request
//   - instance with fields → as-is (set/new)
//   - a stored instance not mentioned in incoming → removed
//
// clone is required: the keep path must not mutate stored structs (they're shared with the store).
func resolveList[T credInstance](incoming, stored []T, clone func(T) T) []T {
	byID := make(map[string]T, len(stored))
	for _, s := range stored {
		byID[s.credID()] = s
	}

	var out []T
	for _, in := range incoming {
		kept, hasKept := byID[in.credID()]
		if in.isEmpty() {
			if in.credID() == "" {
				continue // empty and no ID — junk
			}
			if !hasKept {
				continue
			}
			c := clone(kept)
			m := c.getMeta()       // stored ID
			inMeta := in.getMeta() // label/proxy from the request (editable without re-supplying credentials)
			m.Label = inMeta.Label
			// Proxy is masked in the API (ToInfo): the client only sees the host. A masked
			// value (contains •) = "leave unchanged"; a real value = set; empty = clear.
			m.Proxy = keepProxy(inMeta.Proxy, m.Proxy)
			c.setMeta(m)
			out = append(out, c)
			continue
		}
		// Non-empty instance (new/rotated secrets). Take incoming, but the edit form doesn't
		// send the existing instance's bot-owned fields — keep them so they aren't lost
		// (identity/last_sync/token_id/mode/sync_days). Proxy follows the same sentinel rule.
		if hasKept {
			km := kept.getMeta()
			m := in.getMeta()
			m.TokenID = km.TokenID
			m.Mode = km.Mode
			m.Identity = km.Identity
			m.LastSyncAt = km.LastSyncAt
			m.SyncDays = km.SyncDays
			m.Proxy = keepProxy(m.Proxy, km.Proxy)
			in.setMeta(m)
		}
		out = append(out, in)
	}
	return out
}

func cloneCSFloat(c *CSFloatCredentials) *CSFloatCredentials {
	cp := *c
	cp.Identity = cloneIdentity(cp.Identity)
	return &cp
}
func cloneDMarket(c *DMarketCredentials) *DMarketCredentials {
	cp := *c
	cp.Identity = cloneIdentity(cp.Identity)
	return &cp
}
func cloneCSMoney(c *CSMoneyCredentials) *CSMoneyCredentials {
	cp := *c
	cp.Identity = cloneIdentity(cp.Identity)
	return &cp
}
func cloneBuff163(c *Buff163Credentials) *Buff163Credentials {
	cp := *c
	cp.Identity = cloneIdentity(cp.Identity)
	return &cp
}
func cloneYouPin(c *YouPinCredentials) *YouPinCredentials {
	cp := *c
	cp.Identity = cloneIdentity(cp.Identity)
	return &cp
}

// cloneIdentity deep-copies a *BoundIdentity (for clone+merge without mutating stored).
func cloneIdentity(b *BoundIdentity) *BoundIdentity {
	if b == nil {
		return nil
	}
	cp := *b
	return &cp
}

// Resolve builds the final credential set from the update request plus the stored state.
func (mc *MultiCredentials) Resolve(stored *MultiCredentials) MultiCredentials {
	final := MultiCredentials{
		CSFloat: resolveList(mc.CSFloat, stored.CSFloat, cloneCSFloat),
		DMarket: resolveList(mc.DMarket, stored.DMarket, cloneDMarket),
		CSMoney: resolveList(mc.CSMoney, stored.CSMoney, cloneCSMoney),
		Buff163: resolveList(mc.Buff163, stored.Buff163, cloneBuff163),
		YouPin:  resolveList(mc.YouPin, stored.YouPin, cloneYouPin),
	}
	final.EnsureIDs()
	return final
}

// MissingProxy reports whether any server-synced instance lacks an effective proxy.
// Buff163 is excluded: it syncs via the extension and the server proxy doesn't apply to it.
func (mc *MultiCredentials) MissingProxy(accountProxy string) bool {
	if accountProxy != "" {
		return false // the account proxy covers everyone
	}
	for _, c := range mc.CSFloat {
		if c.Proxy == "" {
			return true
		}
	}
	for _, c := range mc.DMarket {
		if c.Proxy == "" {
			return true
		}
	}
	for _, c := range mc.CSMoney {
		if c.Proxy == "" {
			return true
		}
	}
	return false
}

// MaskedInstance is a credential instance with masked values (for the edit UI).
type MaskedInstance struct {
	ID      string `json:"id"`
	Label   string `json:"label,omitempty"`
	TokenID string `json:"token_id,omitempty"`
	// Proxy — masked (only host/IP visible, credentials and port hidden). For display.
	Proxy string `json:"proxy,omitempty"`
	// Mode — "server" (default) or "live" (synced via the extension).
	Mode string `json:"mode,omitempty"`
	// Identity — the instance's bound steam_id/nickname (for live; appears for server once captured).
	Identity *BoundIdentity `json:"identity,omitempty"`
	// LastSync — last successful sync of THIS instance (RFC3339)
	LastSync string `json:"last_sync,omitempty"`
	// SyncDays — this instance's sync depth (days); nil → platform/account default.
	SyncDays *int              `json:"sync_days,omitempty"`
	Fields   map[string]string `json:"fields"`
}

// AccountInfo is the public view of an account (without credentials).
type AccountInfo struct {
	ID                string                      `json:"id"`
	Name              string                      `json:"name"`
	Proxy             string                      `json:"proxy,omitempty"`
	Platforms         []string                    `json:"platforms"`
	MaskedCredentials map[string][]MaskedInstance `json:"masked_credentials,omitempty"`
	CreatedAt         string                      `json:"created_at"`
	LastSync          string                      `json:"last_sync,omitempty"`
	TradeCount        int                         `json:"trade_count,omitempty"`
	Health            map[string]PlatformHealth   `json:"health,omitempty"`
	SyncConfig        *SyncConfig                 `json:"sync_config,omitempty"`
	SkinCounts        map[string]int              `json:"skin_counts,omitempty"` // platform → record count (purchases+sales)
	TotalBought       int                         `json:"total_bought,omitempty"` // total bought, cents (as scraped, fees excluded)
	TotalSold         int                         `json:"total_sold,omitempty"`   // total sold, cents
}

// ToInfo converts an account into its public view with masked credentials.
func (a *TradingAccount) ToInfo() AccountInfo {
	info := AccountInfo{
		ID:         a.ID,
		Name:       a.Name,
		Proxy:      maskProxy(a.Proxy),
		Platforms:  a.Platforms.ActivePlatforms(),
		CreatedAt:  a.CreatedAt.Format(time.RFC3339),
		TradeCount: a.TradeCount,
		Health:     a.Health,
		SyncConfig: a.SyncConfig,
	}
	if a.LastSync != nil {
		info.LastSync = a.LastSync.Format(time.RFC3339)
	}

	masked := make(map[string][]MaskedInstance)
	for _, c := range a.Platforms.CSFloat {
		masked["csfloat"] = append(masked["csfloat"], MaskedInstance{
			ID: c.ID, Label: c.Label, Proxy: maskProxy(c.Proxy), Mode: c.Mode, Identity: c.Identity,
			LastSync: rfc3339OrEmpty(c.LastSyncAt), SyncDays: c.SyncDays,
			Fields: map[string]string{"api_key": maskString(c.APIKey)},
		})
	}
	for _, c := range a.Platforms.DMarket {
		masked["dmarket"] = append(masked["dmarket"], MaskedInstance{
			ID: c.ID, Label: c.Label, Proxy: maskProxy(c.Proxy), Mode: c.Mode, Identity: c.Identity,
			LastSync: rfc3339OrEmpty(c.LastSyncAt), SyncDays: c.SyncDays,
			Fields: map[string]string{
				"public_key":  maskString(c.PublicKey),
				"private_key": maskString(c.PrivateKey),
			},
		})
	}
	for _, c := range a.Platforms.CSMoney {
		masked["csmoney"] = append(masked["csmoney"], MaskedInstance{
			ID: c.ID, Label: c.Label, TokenID: c.TokenID, Proxy: maskProxy(c.Proxy), Mode: c.Mode, Identity: c.Identity,
			LastSync: rfc3339OrEmpty(c.LastSyncAt), SyncDays: c.SyncDays,
			Fields: map[string]string{
				"cookie":     maskString(c.Cookie),
				"user_agent": maskString(c.UserAgent),
			},
		})
	}
	for _, c := range a.Platforms.Buff163 {
		masked["buff163"] = append(masked["buff163"], MaskedInstance{
			ID: c.ID, Label: c.Label, TokenID: c.TokenID, Mode: c.Mode, Identity: c.Identity,
			LastSync: rfc3339OrEmpty(c.LastSyncAt), SyncDays: c.SyncDays,
			Fields: map[string]string{"cookie": maskString(c.Cookie)},
		})
	}
	for _, c := range a.Platforms.YouPin {
		masked["youpin"] = append(masked["youpin"], MaskedInstance{
			ID: c.ID, Label: c.Label, TokenID: c.TokenID, Mode: c.Mode, Identity: c.Identity,
			LastSync: rfc3339OrEmpty(c.LastSyncAt), SyncDays: c.SyncDays,
			Fields: map[string]string{}, // live-only: no secrets
		})
	}
	if len(masked) > 0 {
		info.MaskedCredentials = masked
	}

	return info
}

// rfc3339OrEmpty formats an optional time (nil → "").
func rfc3339OrEmpty(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Format(time.RFC3339)
}

// maskProxy returns a proxy for display in the UI: only host/IP is shown, everything else
// (user:pass, port) is hidden behind bullets. The raw proxy is never exposed — protecting
// credentials in case the session is compromised (same as API keys). "" → "". Unparseable → "••••".
// It uses the same ParseProxyURL as real connections, so masking matches parsing.
func maskProxy(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := platforms.ParseProxyURL(raw)
	if err != nil || u.Hostname() == "" {
		return "••••"
	}
	var b strings.Builder
	if u.Scheme != "" {
		b.WriteString(u.Scheme)
		b.WriteString("://")
	}
	if u.User != nil {
		b.WriteString("••••@")
	}
	b.WriteString(u.Hostname())
	if u.Port() != "" {
		b.WriteString(":••••")
	}
	return b.String()
}

// isMaskedProxy reports whether a proxy string is masked (contains a bullet •).
// Real proxy URLs never contain that character → a reliable "leave unchanged" sentinel.
func isMaskedProxy(s string) bool {
	return strings.Contains(s, "•")
}

// keepProxy decides the final proxy on save: masked input (the client didn't edit the field)
// → keep stored; otherwise take incoming (real = set, empty = clear).
func keepProxy(incoming, stored string) string {
	if isMaskedProxy(incoming) {
		return stored
	}
	return incoming
}

// maskString masks a string: "sk-abcdefgh123" → "sk••••23"
func maskString(s string) string {
	runes := []rune(s)
	n := len(runes)
	if n == 0 {
		return ""
	}
	if n <= 4 {
		return "••••"
	}

	// Show the first 2 and last 2 characters
	prefix := 2
	suffix := 2
	if n <= 6 {
		prefix = 1
		suffix = 1
	}

	masked := string(runes[:prefix]) + "••••" + string(runes[n-suffix:])
	return masked
}
