package accounts

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"gws-prod/internal/crypto"
)

const ACCOUNTS_FILE = "accounts.enc"

// AccountStore is a thread-safe, encrypted store of trading accounts.
// sid binds the blob to the user via the AAD — protection against swap attacks.
type AccountStore struct {
	mu       sync.RWMutex
	accounts map[string]*TradingAccount // id → *TradingAccount
	dataDir  string
	filePath string
	cm       *crypto.CryptoManager
	aad      string
}

// persistedAccounts is the on-disk format of the encrypted file.
type persistedAccounts struct {
	Accounts []TradingAccount `json:"accounts"`
}

// NewAccountStore creates the store and loads accounts. sid binds the AAD blob → user.
func NewAccountStore(dataDir string, cm *crypto.CryptoManager, sid string) (*AccountStore, error) {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}

	s := &AccountStore{
		accounts: make(map[string]*TradingAccount),
		dataDir:  dataDir,
		filePath: filepath.Join(dataDir, ACCOUNTS_FILE),
		cm:       cm,
		aad:      crypto.AADAccounts(sid),
	}

	if err := s.load(); err != nil {
		return nil, fmt.Errorf("load accounts: %w", err)
	}

	return s, nil
}

// List returns the public view of every account.
func (s *AccountStore) List() []AccountInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Stable order: by creation date (insertion order), ID as tiebreaker.
	// Without sorting, map iteration is random → cards would shuffle on every request.
	accs := make([]*TradingAccount, 0, len(s.accounts))
	for _, acc := range s.accounts {
		accs = append(accs, acc)
	}
	sort.Slice(accs, func(i, j int) bool {
		if !accs[i].CreatedAt.Equal(accs[j].CreatedAt) {
			return accs[i].CreatedAt.Before(accs[j].CreatedAt)
		}
		return accs[i].ID < accs[j].ID
	})
	infos := make([]AccountInfo, 0, len(accs))
	for _, acc := range accs {
		infos = append(infos, acc.ToInfo())
	}
	return infos
}

// Get returns a copy of the account by ID — safe for concurrent reads.
func (s *AccountStore) Get(id string) (*TradingAccount, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	acc, ok := s.accounts[id]
	if !ok {
		return nil, false
	}
	cp := *acc
	return &cp, true
}

// Add creates a new trading account (at least one platform is required).
func (s *AccountStore) Add(name, proxy string, platforms MultiCredentials) (*TradingAccount, error) {
	if !platforms.HasAny() {
		return nil, fmt.Errorf("at least one platform is required")
	}
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}

	id, err := generateID()
	if err != nil {
		return nil, fmt.Errorf("generate id: %w", err)
	}

	platforms.EnsureIDs()

	acc := &TradingAccount{
		ID:        id,
		Name:      name,
		Proxy:     proxy,
		Platforms: platforms,
		CreatedAt: time.Now(),
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.accounts[id] = acc
	if err := s.persist(); err != nil {
		delete(s.accounts, id)
		return nil, fmt.Errorf("persist: %w", err)
	}

	return acc, nil
}

// ResolveLiveAccount finds the account whose platform live instance is bound to identity,
// or creates a new one. Identity is bot-owned: on a match, nickname/ids are updated.
// identity.Key() must be non-empty (a steam_id or platform_user_id is present).
// A "wrong history into wrong account" mismatch is impossible — resolution is BY identity.
func (s *AccountStore) ResolveLiveAccount(platform Platform, identity BoundIdentity, label, tokenID string) (acctID, instanceID string, created bool, err error) {
	if identity.Key() == "" {
		return "", "", false, fmt.Errorf("identity is empty: no steam_id or platform_user_id")
	}
	if platform != PlatformCSMoney && platform != PlatformBuff163 && platform != PlatformYouPin {
		return "", "", false, fmt.Errorf("platform %q does not support live mode", platform)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// 1. Exact match: a live instance of THIS platform by steam_id/key → refresh and return.
	for _, acc := range s.accounts {
		if instID := matchLiveInstance(acc, platform, identity); instID != "" {
			refreshIdentity(acc, platform, instID, identity, label, tokenID)
			if err := s.persist(); err != nil {
				return "", "", false, fmt.Errorf("persist identity refresh: %w", err)
			}
			return acc.ID, instID, false, nil
		}
	}

	// 2. Consolidate by steam_id: an account with ANY live instance of the same Steam → add
	// this platform's instance to it (one Steam identity = one account across all platforms).
	if identity.SteamID != "" {
		for _, acc := range s.accounts {
			if accountHasSteam(acc, identity.SteamID) {
				instID := addLiveInstance(acc, platform, identity, label, tokenID)
				if err := s.persist(); err != nil {
					return "", "", false, fmt.Errorf("persist add live instance: %w", err)
				}
				return acc.ID, instID, false, nil
			}
		}
	}

	// 3. Not found → new account with a single live instance.
	newID, err := generateID()
	if err != nil {
		return "", "", false, fmt.Errorf("generate id: %w", err)
	}
	instID := newInstanceID()
	name := identity.Nickname
	if name == "" {
		name = string(platform) + "-" + shortKey(identity.Key())
	}
	bound := identity
	bound.InitializedAt = time.Now()

	acc := &TradingAccount{
		ID:        newID,
		Name:      name,
		CreatedAt: time.Now(),
		Platforms: newLivePlatform(platform, instID, &bound, label, tokenID),
	}
	s.accounts[newID] = acc
	if err := s.persist(); err != nil {
		delete(s.accounts, newID)
		return "", "", false, fmt.Errorf("persist new live account: %w", err)
	}
	return newID, instID, true, nil
}

// FindLiveAccount is a read-only resolve of an account by identity (does NOT create, does NOT persist).
// For the live plan: steps 1+2 from ResolveLiveAccount. instanceID is non-empty only on an exact
// platform match (step 2 / consolidation by steam returns acctID without an instance).
func (s *AccountStore) FindLiveAccount(platform Platform, identity BoundIdentity) (acctID, instanceID string, ok bool) {
	if identity.Key() == "" {
		return "", "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, acc := range s.accounts {
		if instID := matchLiveInstance(acc, platform, identity); instID != "" {
			return acc.ID, instID, true
		}
	}
	if identity.SteamID != "" {
		for _, acc := range s.accounts {
			if accountHasSteam(acc, identity.SteamID) {
				return acc.ID, "", true
			}
		}
	}
	return "", "", false
}

// StampInstanceSteam writes steam_id into a platform instance's Identity (captured during a
// server sync, e.g. csfloat /me). Idempotent: persists only on change. Doesn't touch Mode (stays server).
// Needed for consolidation: live csmoney/buff bind to the account with the same steam_id.
func (s *AccountStore) StampInstanceSteam(acctID string, platform Platform, instanceID, steamID, avatar string) error {
	if steamID == "" || instanceID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	acc, ok := s.accounts[acctID]
	if !ok {
		return fmt.Errorf("account %q not found", acctID)
	}

	changed := false
	apply := func(m *CredMeta) {
		if m.Identity == nil {
			m.Identity = &BoundIdentity{}
		}
		if m.Identity.SteamID != steamID {
			m.Identity.SteamID = steamID
			if m.Identity.InitializedAt.IsZero() {
				m.Identity.InitializedAt = time.Now()
			}
			changed = true
		}
		// Refresh the avatar on every sync (it can change in Steam) — LWW.
		if avatar != "" && m.Identity.Avatar != avatar {
			m.Identity.Avatar = avatar
			changed = true
		}
	}
	switch platform {
	case PlatformCSFloat:
		for _, c := range acc.Platforms.CSFloat {
			if c.ID == instanceID {
				apply(&c.CredMeta)
			}
		}
	case PlatformDMarket:
		for _, c := range acc.Platforms.DMarket {
			if c.ID == instanceID {
				apply(&c.CredMeta)
			}
		}
	}
	if changed {
		return s.persist()
	}
	return nil
}

// StampInstanceSync records the time of an INSTANCE's last successful sync.
// The instance is looked up by ID across all platforms (IDs are unique). It always assigns
// a new pointer (no in-place mutation) so clone snapshots stay consistent.
func (s *AccountStore) StampInstanceSync(acctID, instanceID string, t time.Time) error {
	if instanceID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	acc, ok := s.accounts[acctID]
	if !ok {
		return fmt.Errorf("account %q not found", acctID)
	}

	changed := false
	stamp := func(m *CredMeta) {
		if m.ID == instanceID {
			ts := t
			m.LastSyncAt = &ts
			changed = true
		}
	}
	for _, c := range acc.Platforms.CSFloat {
		stamp(&c.CredMeta)
	}
	for _, c := range acc.Platforms.DMarket {
		stamp(&c.CredMeta)
	}
	for _, c := range acc.Platforms.CSMoney {
		stamp(&c.CredMeta)
	}
	for _, c := range acc.Platforms.Buff163 {
		stamp(&c.CredMeta)
	}
	for _, c := range acc.Platforms.YouPin {
		stamp(&c.CredMeta)
	}
	if changed {
		return s.persist()
	}
	return nil
}

// SetInstanceSyncDays sets a per-instance sync depth (days back). days==nil or <=0 →
// reset to the platform/account default (see ResolveSyncFor). The instance is looked up by ID
// across all platforms (IDs are unique). For an existing account, the site is the source of truth.
func (s *AccountStore) SetInstanceSyncDays(acctID, instanceID string, days *int) error {
	if instanceID == "" {
		return fmt.Errorf("instance_id is required")
	}
	if days != nil && *days <= 0 {
		days = nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	acc, ok := s.accounts[acctID]
	if !ok {
		return fmt.Errorf("account %q not found", acctID)
	}

	found := false
	set := func(m *CredMeta) {
		if m.ID == instanceID {
			m.SyncDays = days
			found = true
		}
	}
	for _, c := range acc.Platforms.CSFloat {
		set(&c.CredMeta)
	}
	for _, c := range acc.Platforms.DMarket {
		set(&c.CredMeta)
	}
	for _, c := range acc.Platforms.CSMoney {
		set(&c.CredMeta)
	}
	for _, c := range acc.Platforms.Buff163 {
		set(&c.CredMeta)
	}
	for _, c := range acc.Platforms.YouPin {
		set(&c.CredMeta)
	}
	if !found {
		return fmt.Errorf("instance %q not found", instanceID)
	}
	return s.persist()
}

// SeedPlatformSyncDays sets a platform's sync depth at the FIRST account creation (from the
// extension setting) so the site shows the same value right away. Doesn't touch it if the user
// already set days (the site is the source of truth for an existing account). Idempotent.
func (s *AccountStore) SeedPlatformSyncDays(acctID, platform string, days int) error {
	if days <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	acc, ok := s.accounts[acctID]
	if !ok {
		return fmt.Errorf("account %q not found", acctID)
	}
	if acc.SyncConfig == nil {
		acc.SyncConfig = &SyncConfig{}
	}
	if acc.SyncConfig.Platforms == nil {
		acc.SyncConfig.Platforms = map[string]PlatformSyncConfig{}
	}
	pc := acc.SyncConfig.Platforms[platform]
	if pc.Days != nil {
		return nil // already set by the user — don't overwrite
	}
	d := days
	pc.Days = &d
	acc.SyncConfig.Platforms[platform] = pc
	return s.persist()
}

// MoveInstanceResult is the outcome of moving an instance between accounts.
type MoveInstanceResult struct {
	Platform       Platform
	ToAccountID    string
	ToAccountName  string
	SourceDeleted  bool // the source emptied out (0 instances) and was deleted
	SoleOfPlatform bool // the instance was the only one of its platform in the source → records can be moved precisely
}

// MoveInstance moves a credential instance from one account to another (toID == "" → new account).
// The health status moves with it. A source left without a single instance is deleted.
func (s *AccountStore) MoveInstance(fromID, instanceID, toID string) (*MoveInstanceResult, error) {
	if instanceID == "" {
		return nil, fmt.Errorf("instance_id is required")
	}
	if toID == fromID {
		return nil, fmt.Errorf("source and target are the same account")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	from, ok := s.accounts[fromID]
	if !ok {
		return nil, fmt.Errorf("account %q not found", fromID)
	}
	// Validate the target BEFORE extracting — so we don't lose the instance halfway.
	var to *TradingAccount
	if toID != "" {
		to, ok = s.accounts[toID]
		if !ok {
			return nil, fmt.Errorf("target account %q not found", toID)
		}
	}

	res := &MoveInstanceResult{}

	// Extract the instance from the source (explicitly per platform).
	var (
		csf *CSFloatCredentials
		dm  *DMarketCredentials
		csm *CSMoneyCredentials
		bf  *Buff163Credentials
		yp  *YouPinCredentials
	)
	for i, c := range from.Platforms.CSFloat {
		if c.ID == instanceID {
			csf, res.Platform, res.SoleOfPlatform = c, PlatformCSFloat, len(from.Platforms.CSFloat) == 1
			from.Platforms.CSFloat = append(from.Platforms.CSFloat[:i], from.Platforms.CSFloat[i+1:]...)
			break
		}
	}
	for i, c := range from.Platforms.DMarket {
		if c.ID == instanceID {
			dm, res.Platform, res.SoleOfPlatform = c, PlatformDMarket, len(from.Platforms.DMarket) == 1
			from.Platforms.DMarket = append(from.Platforms.DMarket[:i], from.Platforms.DMarket[i+1:]...)
			break
		}
	}
	for i, c := range from.Platforms.CSMoney {
		if c.ID == instanceID {
			csm, res.Platform, res.SoleOfPlatform = c, PlatformCSMoney, len(from.Platforms.CSMoney) == 1
			from.Platforms.CSMoney = append(from.Platforms.CSMoney[:i], from.Platforms.CSMoney[i+1:]...)
			break
		}
	}
	for i, c := range from.Platforms.Buff163 {
		if c.ID == instanceID {
			bf, res.Platform, res.SoleOfPlatform = c, PlatformBuff163, len(from.Platforms.Buff163) == 1
			from.Platforms.Buff163 = append(from.Platforms.Buff163[:i], from.Platforms.Buff163[i+1:]...)
			break
		}
	}
	for i, c := range from.Platforms.YouPin {
		if c.ID == instanceID {
			yp, res.Platform, res.SoleOfPlatform = c, PlatformYouPin, len(from.Platforms.YouPin) == 1
			from.Platforms.YouPin = append(from.Platforms.YouPin[:i], from.Platforms.YouPin[i+1:]...)
			break
		}
	}
	if csf == nil && dm == nil && csm == nil && bf == nil && yp == nil {
		return nil, fmt.Errorf("instance %q not found in account %q", instanceID, fromID)
	}

	// Target: an existing account or a new one.
	if to == nil {
		newID, err := generateID()
		if err != nil {
			return nil, fmt.Errorf("generate id: %w", err)
		}
		name := ""
		switch {
		case csf != nil:
			name = csf.Label
		case dm != nil:
			name = dm.Label
		case csm != nil:
			name = csm.Label
			if name == "" && csm.Identity != nil {
				name = csm.Identity.Nickname
			}
		case bf != nil:
			name = bf.Label
			if name == "" && bf.Identity != nil {
				name = bf.Identity.Nickname
			}
		case yp != nil:
			name = yp.Label
			if name == "" && yp.Identity != nil {
				name = yp.Identity.Nickname
			}
		}
		if name == "" {
			name = from.Name + " · " + string(res.Platform)
		}
		to = &TradingAccount{ID: newID, Name: name, CreatedAt: time.Now()}
		s.accounts[newID] = to
	}

	switch res.Platform {
	case PlatformCSFloat:
		to.Platforms.CSFloat = append(to.Platforms.CSFloat, csf)
	case PlatformDMarket:
		to.Platforms.DMarket = append(to.Platforms.DMarket, dm)
	case PlatformCSMoney:
		to.Platforms.CSMoney = append(to.Platforms.CSMoney, csm)
	case PlatformBuff163:
		to.Platforms.Buff163 = append(to.Platforms.Buff163, bf)
	case PlatformYouPin:
		to.Platforms.YouPin = append(to.Platforms.YouPin, yp)
	}
	res.ToAccountID = to.ID
	res.ToAccountName = to.Name

	// The health status travels with the instance.
	if h, ok := from.Health[instanceID]; ok {
		if to.Health == nil {
			to.Health = make(map[string]PlatformHealth)
		}
		to.Health[instanceID] = h
		delete(from.Health, instanceID)
	}

	// Source emptied out completely → delete it.
	if len(from.Platforms.CSFloat)+len(from.Platforms.DMarket)+len(from.Platforms.CSMoney)+len(from.Platforms.Buff163)+len(from.Platforms.YouPin) == 0 {
		delete(s.accounts, fromID)
		res.SourceDeleted = true
	}

	if err := s.persist(); err != nil {
		return nil, fmt.Errorf("persist move: %w", err)
	}
	return res, nil
}

// matchLiveInstance returns the id of the platform's live instance matching by steam_id OR
// identity key, or "" if none.
func matchLiveInstance(acc *TradingAccount, platform Platform, identity BoundIdentity) string {
	match := func(m CredMeta) bool {
		if !m.IsLive() || m.Identity == nil {
			return false
		}
		if identity.SteamID != "" && m.Identity.SteamID == identity.SteamID {
			return true
		}
		if k := identity.Key(); k != "" && m.Identity.Key() == k {
			return true
		}
		return false
	}
	switch platform {
	case PlatformCSMoney:
		for _, c := range acc.Platforms.CSMoney {
			if match(c.CredMeta) {
				return c.ID
			}
		}
	case PlatformBuff163:
		for _, c := range acc.Platforms.Buff163 {
			if match(c.CredMeta) {
				return c.ID
			}
		}
	case PlatformYouPin:
		for _, c := range acc.Platforms.YouPin {
			if match(c.CredMeta) {
				return c.ID
			}
		}
	}
	return ""
}

// accountHasSteam reports whether the account has an instance (any platform, live OR server)
// with this steam_id. Server instances count too: csfloat/dmarket store steam_id (captured during
// sync), and live csmoney/buff should bind to an existing account of the same Steam identity.
func accountHasSteam(acc *TradingAccount, steamID string) bool {
	if steamID == "" {
		return false
	}
	has := func(m CredMeta) bool { return m.Identity != nil && m.Identity.SteamID == steamID }
	for _, c := range acc.Platforms.CSMoney {
		if has(c.CredMeta) {
			return true
		}
	}
	for _, c := range acc.Platforms.Buff163 {
		if has(c.CredMeta) {
			return true
		}
	}
	for _, c := range acc.Platforms.YouPin {
		if has(c.CredMeta) {
			return true
		}
	}
	for _, c := range acc.Platforms.CSFloat {
		if has(c.CredMeta) {
			return true
		}
	}
	for _, c := range acc.Platforms.DMarket {
		if has(c.CredMeta) {
			return true
		}
	}
	return false
}

// addLiveInstance adds a new platform live instance to the account and returns its id.
func addLiveInstance(acc *TradingAccount, platform Platform, identity BoundIdentity, label, tokenID string) string {
	instID := newInstanceID()
	bound := identity
	bound.InitializedAt = time.Now()
	meta := CredMeta{ID: instID, Label: label, TokenID: tokenID, Mode: ModeLive, Identity: &bound}
	switch platform {
	case PlatformCSMoney:
		acc.Platforms.CSMoney = append(acc.Platforms.CSMoney, &CSMoneyCredentials{CredMeta: meta})
	case PlatformBuff163:
		acc.Platforms.Buff163 = append(acc.Platforms.Buff163, &Buff163Credentials{CredMeta: meta})
	case PlatformYouPin:
		acc.Platforms.YouPin = append(acc.Platforms.YouPin, &YouPinCredentials{CredMeta: meta})
	}
	return instID
}

// newLivePlatform returns MultiCredentials with a single platform live instance (no secrets).
func newLivePlatform(platform Platform, instID string, identity *BoundIdentity, label, tokenID string) MultiCredentials {
	meta := CredMeta{ID: instID, Label: label, TokenID: tokenID, Mode: ModeLive, Identity: identity}
	var mc MultiCredentials
	switch platform {
	case PlatformCSMoney:
		mc.CSMoney = []*CSMoneyCredentials{{CredMeta: meta}}
	case PlatformBuff163:
		mc.Buff163 = []*Buff163Credentials{{CredMeta: meta}}
	case PlatformYouPin:
		mc.YouPin = []*YouPinCredentials{{CredMeta: meta}}
	}
	return mc
}

// refreshIdentity updates the instance's bot-owned identity fields (nickname/ids drift over time).
func refreshIdentity(acc *TradingAccount, platform Platform, instID string, identity BoundIdentity, label, tokenID string) {
	apply := func(m *CredMeta) {
		if label != "" {
			m.Label = label // LWW: renaming the token in Settings updates the instance label on the next sync
		}
		if tokenID != "" {
			m.TokenID = tokenID // stable reference to the token (the UI resolves its name on the fly)
		}
		if m.Identity == nil {
			m.Identity = &BoundIdentity{}
		}
		if identity.SteamID != "" {
			m.Identity.SteamID = identity.SteamID
		}
		if identity.PlatformUserID != "" {
			m.Identity.PlatformUserID = identity.PlatformUserID
		}
		if identity.Nickname != "" {
			m.Identity.Nickname = identity.Nickname
		}
		if m.Identity.InitializedAt.IsZero() {
			m.Identity.InitializedAt = time.Now()
		}
	}
	switch platform {
	case PlatformCSMoney:
		for _, c := range acc.Platforms.CSMoney {
			if c.ID == instID {
				apply(&c.CredMeta)
			}
		}
	case PlatformBuff163:
		for _, c := range acc.Platforms.Buff163 {
			if c.ID == instID {
				apply(&c.CredMeta)
			}
		}
	case PlatformYouPin:
		for _, c := range acc.Platforms.YouPin {
			if c.ID == instID {
				apply(&c.CredMeta)
			}
		}
	}
}

// shortKey returns a short tail of the identity key for a default account name.
func shortKey(key string) string {
	for i := 0; i < len(key); i++ {
		if key[i] == ':' {
			key = key[i+1:]
			break
		}
	}
	if len(key) > 8 {
		key = key[len(key)-8:]
	}
	return key
}

// Remove deletes an account by ID.
func (s *AccountStore) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.accounts[id]; !exists {
		return fmt.Errorf("account %q not found", id)
	}

	old := s.accounts[id]
	delete(s.accounts, id)

	if err := s.persist(); err != nil {
		s.accounts[id] = old
		return fmt.Errorf("persist: %w", err)
	}

	return nil
}

// Update updates an account: name, proxy, and/or individual platforms.
// Platforms are merged: CSFloat != nil → update, nil → keep current.
func (s *AccountStore) Update(id string, name string, proxy *string, platforms *MultiCredentials, syncConfig *SyncConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	acc, exists := s.accounts[id]
	if !exists {
		return fmt.Errorf("account %q not found", id)
	}

	// Snapshot for rollback if persist fails
	old := *acc

	if name != "" {
		acc.Name = name
	}
	if proxy != nil {
		acc.Proxy = *proxy
	}
	if syncConfig != nil {
		acc.SyncConfig = syncConfig
	}

	// Platforms arrive already resolved (by the handler) — replace wholesale
	if platforms != nil {
		acc.Platforms = *platforms
		// Clean up health entries for removed instances
		valid := make(map[string]bool)
		for _, id := range acc.Platforms.InstanceIDs() {
			valid[id] = true
		}
		for k := range acc.Health {
			if !valid[k] {
				delete(acc.Health, k)
			}
		}
	}

	if err := s.persist(); err != nil {
		*acc = old
		return fmt.Errorf("persist: %w", err)
	}
	return nil
}

// UpdateSyncInfo updates the last-sync info.
func (s *AccountStore) UpdateSyncInfo(id string, syncTime time.Time, tradeCount int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	acc, exists := s.accounts[id]
	if !exists {
		return fmt.Errorf("account %q not found", id)
	}

	acc.LastSync = &syncTime
	acc.TradeCount = tradeCount

	return s.persist()
}

// UpdateHealth updates a platform's credential-check status (called from sync/live-test).
func (s *AccountStore) UpdateHealth(id, platform string, ok bool, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	acc, exists := s.accounts[id]
	if !exists {
		return fmt.Errorf("account %q not found", id)
	}

	if acc.Health == nil {
		acc.Health = make(map[string]PlatformHealth)
	}
	acc.Health[platform] = PlatformHealth{
		OK:        ok,
		Error:     errMsg,
		CheckedAt: time.Now(),
	}

	return s.persist()
}

// load reads accounts from the encrypted file.
func (s *AccountStore) load() error {
	if _, err := os.Stat(s.filePath); os.IsNotExist(err) {
		return nil // file not created yet
	}

	var pd persistedAccounts
	if err := crypto.LoadEncryptedJSON(s.cm, s.filePath, s.aad, &pd); err != nil {
		return fmt.Errorf("load encrypted: %w", err)
	}

	for i := range pd.Accounts {
		acc := pd.Accounts[i]
		s.accounts[acc.ID] = &acc
	}

	return nil
}

// persist writes accounts to the encrypted file (call under Lock!).
func (s *AccountStore) persist() error {
	pd := persistedAccounts{
		Accounts: make([]TradingAccount, 0, len(s.accounts)),
	}

	for _, acc := range s.accounts {
		pd.Accounts = append(pd.Accounts, *acc)
	}

	return crypto.SaveEncryptedJSON(s.cm, s.filePath, s.aad, pd)
}

// generateID returns 128-bit random hex (32 chars). 32 bits gave a birthday-collision risk
// around ~2^16 accounts; 128 bits makes collisions effectively impossible.
func generateID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
