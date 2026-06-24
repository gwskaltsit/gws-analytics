/* ============================================================
   GWS Hub — Accounts Management (Multi-Platform)
   Vanilla JS, no dependencies
   ============================================================ */

'use strict';

/* --- Constants ------------------------------------------------ */
const API_BASE = '/api/accounts';
// Legacy storage key — no longer used (cookie session). Clear it if left over from an old version.
try { localStorage.removeItem('gws_api_key'); } catch (e) {}

// Platform colors
const PLATFORM_COLORS = {
  csfloat: '#42a5f5',
  dmarket: '#00e676',
  csmoney: '#f06292',
  buff163: '#f4a460',
  youpin: '#ffd54f',
};

const PLATFORM_LABELS = {
  csfloat: 'CSFloat',
  dmarket: 'DMarket',
  csmoney: 'CS.Money',
  buff163: 'Buff163',
  youpin: 'YouPin898',
};

// Buff163 extension — auto-detected via the content script bridge
let buffExtAvailable = false;

// GWS Helper bridge (the extension's bridge.js on this page): ping/pong + live-sync results
let helperBridge = false;
window.addEventListener('gws-helper-pong', () => {
  helperBridge = true;
  const link = document.getElementById('helper-link');
  if (link) {
    link.classList.add('header__helper--connected');
    link.title = 'GWS Helper connected — live sync for CS.Money/Buff163/YouPin is available from this page';
  }
  refreshHelperModalStatus();
});

// --- Helper modal: bridge status + install ---
const helperModal = document.getElementById('helper-modal');

function refreshHelperModalStatus() {
  const st = document.getElementById('helper-status');
  const tx = document.getElementById('helper-status-text');
  const btn = document.getElementById('helper-install-btn');
  if (!st || !tx || !btn) return;
  if (helperBridge) {
    st.classList.add('helper-modal__status--ok');
    tx.textContent = 'GWS Helper connected to this page ✓';
    btn.textContent = 'Reinstall / update';
  } else {
    st.classList.remove('helper-modal__status--ok');
    tx.textContent = 'Bridge not found — the extension isn\'t installed/configured (Save in the popup), or the page was opened before it started';
    btn.textContent = 'Install GWS Helper';
  }
}

function openHelperModal(e) {
  if (e) e.preventDefault();
  const warn = document.getElementById('helper-ff-warn');
  if (warn) warn.hidden = navigator.userAgent.includes('Firefox');
  refreshHelperModalStatus();
  helperModal.hidden = false;
  document.body.style.overflow = 'hidden';
}

function closeHelperModal() {
  helperModal.hidden = true;
  document.body.style.overflow = '';
}

document.getElementById('helper-link').addEventListener('click', openHelperModal);
document.getElementById('helper-modal-close').addEventListener('click', closeHelperModal);
document.getElementById('helper-modal-overlay').addEventListener('click', closeHelperModal);
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && helperModal && !helperModal.hidden) closeHelperModal();
});
const buffBannerHelper = document.getElementById('buff-banner-helper');
if (buffBannerHelper) buffBannerHelper.addEventListener('click', openHelperModal);
// Per-platform instance token label, remembered when a sync is triggered from the card —
// so on error (a different account in the browser) we can hint which profile to sync from.
const liveSyncLabels = {};
// Which instance is awaiting the extension's reply per platform (for the inline status chip in the row).
const liveSyncPending = {}; // platform → {accountId, instanceId}
window.addEventListener('gws-helper-sync-result', (ev) => {
  const d = (ev && ev.detail) || {};
  const label = PLATFORM_LABELS[d.platform] || d.platform || 'Helper';
  const pend = liveSyncPending[d.platform];
  delete liveSyncPending[d.platform];
  if (d.ok) {
    if (pend) setInstProgress(pend.accountId, pend.instanceId, 'done', label + ': ' + (d.message || 'done'));
    else showToast(label + ': ' + (d.message || 'sync via Helper complete'), 'success');
    setTimeout(loadAccounts, 1200); // let the "done" state show, then refresh data
  } else {
    const tok = liveSyncLabels[d.platform];
    const where = tok ? ' — sync from the browser/profile with token "' + tok + '"' : '';
    if (pend) setInstProgress(pend.accountId, pend.instanceId, 'error', label + ': ' + (d.error || 'sync failed') + where);
    else showToast(label + ' (Helper): ' + (d.error || 'sync failed') + where, 'error');
  }
});
window.dispatchEvent(new CustomEvent('gws-helper-ping'));

const _buffPending = new Map();  // requestId → {resolve}
let _buffReqCounter = 0;

/* --- State ---------------------------------------------------- */
let accounts = [];
let progressInterval = null;
let editingAccount = null;
let modalDraft = null; // in-memory form draft (guards against accidental close)

/* --- DOM refs ------------------------------------------------- */
const accountGrid    = document.getElementById('account-grid');
const emptyState     = document.getElementById('empty-state');
const skeletonGrid   = document.getElementById('skeleton-grid');
const accountCount   = document.getElementById('account-count');
const fabAdd         = document.getElementById('fab-add');
const emptyAddBtn    = document.getElementById('empty-add-btn');
const toastContainer = document.getElementById('toast-container');

// Modal
const addModal       = document.getElementById('add-modal');
const addModalOverlay = document.getElementById('add-modal-overlay');
const addModalClose  = document.getElementById('add-modal-close');
const addModalTitle  = document.getElementById('add-modal-title');
const addForm        = document.getElementById('add-form');
const addFormError   = document.getElementById('add-form-error');
const addSubmitBtn   = document.getElementById('add-submit-btn');
const addCancelBtn   = document.getElementById('add-cancel-btn');
const accNameInput   = document.getElementById('acc-name');
const accProxyInput  = document.getElementById('acc-proxy');
const credsHint      = document.getElementById('creds-hint');

// Credential panels
const credsPanels = {
  csfloat: document.getElementById('creds-csfloat'),
  dmarket: document.getElementById('creds-dmarket'),
  csmoney: document.getElementById('creds-csmoney'),
  buff163: document.getElementById('creds-buff163'),
};

// Platform sidebar (modal): platform list on the left, the active platform's form on the right.
// Model: "filled = connected". The active platform is the one currently being edited.
const sideItems = {};
document.querySelectorAll('#platform-side .acc-side__item').forEach((item) => {
  sideItems[item.dataset.platform] = item;
});

function setActivePlatform(platform) {
  for (const [p, item] of Object.entries(sideItems)) {
    item.classList.toggle('acc-side__item--active', p === platform);
    credsPanels[p].hidden = (p !== platform);
  }
}

// Marker for "platform has data" (entered now or saved)
// Platform statuses in the left sidebar: whether credentials are set + aggregated per-instance check.
const SIDE_STATUS = {
  ok:        ['✓', 'acc-side__status--ok', 'creds OK'],
  fail:      ['✗', 'acc-side__status--fail', 'check failed'],
  pending:   ['⟳', 'acc-side__status--pending', 'checking…'],
  unknown:   ['?', 'acc-side__status--unknown', 'checked via extension'],
  unchecked: ['○', 'acc-side__status--unchecked', 'creds set, not checked'],
};

function updateSideStatuses() {
  const filled = gatherCredentials();
  for (const [p, item] of Object.entries(sideItems)) {
    const insts = instState[p] || [];
    const count = (filled[p] || []).length;

    // Dot + ×N — whether credentials are set
    item.classList.toggle('acc-side__item--filled', count > 0);
    const countEl = item.querySelector('.acc-side__count');
    if (countEl) countEl.textContent = count > 1 ? '×' + count : '';

    // Check aggregate: pending > fail > ok > unknown > unchecked
    const statusEl = document.getElementById('side-' + p + '-status');
    if (!statusEl) continue;

    const checks = insts.map((i) => i.check).filter(Boolean);
    let state = '';
    if (count > 0) {
      if (checks.includes('pending')) state = 'pending';
      else if (checks.includes('fail')) state = 'fail';
      else if (checks.includes('ok')) state = 'ok';
      else if (checks.includes('unknown')) state = 'unknown';
      else state = 'unchecked';
    }

    const [txt, cls, title] = SIDE_STATUS[state] || ['', '', ''];
    statusEl.textContent = txt;
    statusEl.className = 'acc-side__status' + (cls ? ' ' + cls : '');
    item.title = count > 0
      ? (PLATFORM_LABELS[p] || p) + ': ' + title
      : (PLATFORM_LABELS[p] || p) + ': not configured';
  }
}

// Setup overlay
const setupOverlay   = document.getElementById('setup-overlay');
const setupForm      = document.getElementById('setup-form');
const setupApiKey    = document.getElementById('setup-api-key');
const setupError     = document.getElementById('setup-error');


/* --- Auth (session cookie based) ------------------------------ */
// Before: localStorage('gws_api_key') + 'X-API-Key' header on every request.
// Now: HttpOnly session cookie (JS can't see it) — the browser sends it.
// Login flow: POST /api/auth/login {login, api_key} → the server sets the cookie.

const FETCH_OPTS = { credentials: 'same-origin' }; // cookies are sent automatically

/** Headers for API requests (no X-API-Key — it's in the cookie). */
function apiHeaders(contentType) {
  const headers = {};
  if (contentType) headers['Content-Type'] = contentType;
  return headers;
}

/** POST /api/auth/login. Returns user info or throws. */
async function authLogin(login, apiKey) {
  const resp = await fetch('/api/auth/login', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    credentials: 'same-origin',
    body: JSON.stringify({ login: login, api_key: apiKey }),
  });
  const json = await resp.json().catch(() => ({}));
  if (!resp.ok) throw new Error(json.error || 'Login failed');
  return json.data;
}

/** POST /api/auth/logout. Clears cookie. */
async function authLogout() {
  try {
    await fetch('/api/auth/logout', { method: 'POST', credentials: 'same-origin' });
  } catch (e) { /* ignore */ }
  window.location.reload();
}


/* --- User info (global header) ----------------------------- */

/** Load the user name from /api/auth/me. */
async function fetchMe() {
  try {
    const resp = await fetch('/api/auth/me', { credentials: 'same-origin' });
    if (!resp.ok) return null;
    const json = await resp.json();
    if (json.success && json.data) {
      const el = document.getElementById('header-user');
      if (el) el.textContent = json.data.display + ' (' + json.data.role + ')';
      return json.data;
    }
  } catch (e) {
    // Non-critical
  }
}


/* --- API calls ------------------------------------------------ */

/** GET /api/accounts */
async function fetchAccounts() {
  const resp = await fetch(API_BASE, {
    headers: apiHeaders(),
  });

  if (!resp.ok) {
    const data = await resp.json().catch(() => ({}));
    throw new Error(data.error || 'HTTP ' + resp.status);
  }

  const json = await resp.json();
  return json.data?.accounts || [];
}

/** POST /api/accounts (multi-platform) */
async function addAccount(name, proxy, platforms) {
  const body = { name, platforms };
  if (proxy) body.proxy = proxy;
  const resp = await fetch(API_BASE, {
    method: 'POST',
    headers: apiHeaders('application/json'),
    body: JSON.stringify(body),
  });

  if (!resp.ok) {
    const data = await resp.json().catch(() => ({}));
    throw new Error(data.error || 'HTTP ' + resp.status);
  }

  return await resp.json();
}

/** DELETE /api/accounts?id=X */
async function deleteAccount(id) {
  const resp = await fetch(API_BASE + '?id=' + encodeURIComponent(id), {
    method: 'DELETE',
    headers: apiHeaders(),
  });

  if (!resp.ok) {
    const data = await resp.json().catch(() => ({}));
    throw new Error(data.error || 'HTTP ' + resp.status);
  }

  return await resp.json();
}

/** PUT /api/accounts */
async function updateAccount(body) {
  const resp = await fetch(API_BASE, {
    method: 'PUT',
    headers: apiHeaders('application/json'),
    body: JSON.stringify(body),
  });

  if (!resp.ok) {
    const data = await resp.json().catch(() => ({}));
    throw new Error(data.error || 'HTTP ' + resp.status);
  }

  return await resp.json();
}


/* --- Toast notifications -------------------------------------- */
function showToast(message, type = 'info') {
  const toast = document.createElement('div');
  toast.className = 'acc-toast acc-toast--' + type;

  const icon = document.createElement('span');
  icon.className = 'acc-toast__icon';
  icon.setAttribute('aria-hidden', 'true');
  if (type === 'success') icon.textContent = '\u2713';
  else if (type === 'error') icon.textContent = '\u2717';
  else icon.textContent = '\u2139';

  const text = document.createElement('span');
  text.className = 'acc-toast__text';
  text.textContent = message;

  toast.appendChild(icon);
  toast.appendChild(text);
  toastContainer.appendChild(toast);

  requestAnimationFrame(() => {
    toast.classList.add('acc-toast--visible');
  });

  setTimeout(() => {
    toast.classList.remove('acc-toast--visible');
    toast.addEventListener('transitionend', () => toast.remove(), { once: true });
    setTimeout(() => toast.remove(), 500);
  }, 4000);
}


/* --- Render: Account cards ------------------------------------ */
function renderAccounts(list) {
  accounts = list;
  accountGrid.textContent = '';
  accountCount.textContent = String(list.length);

  if (list.length === 0) {
    accountGrid.style.display = 'none';
    emptyState.style.display = '';
    skeletonGrid.style.display = 'none';
    fabAdd.classList.add('acc-fab--hidden');
    return;
  }

  emptyState.style.display = 'none';
  skeletonGrid.style.display = 'none';
  accountGrid.style.display = '';
  fabAdd.classList.remove('acc-fab--hidden');

  list.forEach((acc, index) => {
    const card = createAccountCard(acc, index);
    accountGrid.appendChild(card);
  });
}

// Short source codes for the BY SOURCE tiles
const SOURCE_CODE = { csfloat: 'CSF', dmarket: 'DM', csmoney: 'CSM', buff163: 'BF', youpin: 'YP' };

function fmtCount(n) {
  return (n || 0).toLocaleString('en-US');
}

function shortAccountId(id) {
  if (!id) return '';
  return id.length > 10 ? '#' + id.slice(0, 4) + '…' + id.slice(-4) : '#' + id;
}

// Steam ID as a clickable profile link — consistent look across the UI.
function steamProfileLink(steamID) {
  const a = document.createElement('a');
  a.className = 'steam-link';
  a.href = 'https://steamcommunity.com/profiles/' + encodeURIComponent(steamID);
  a.target = '_blank';
  a.rel = 'noopener noreferrer';
  a.title = 'Open Steam profile';
  a.textContent = steamID;
  a.addEventListener('click', (e) => e.stopPropagation());
  return a;
}

/* --- Button icons (shared between the footer and instance rows) --- */
const ICON = {
  edit: '<svg width="13" height="13" viewBox="0 0 16 16" fill="none"><path d="M11.5 1.5a1.4 1.4 0 0 1 2 2L5 12l-3.5 1 1-3.5 8-8z" stroke="currentColor" stroke-width="1.5" fill="none"/></svg>',
  sync: '<svg class="acc-card__spin" width="13" height="13" viewBox="0 0 16 16" fill="none"><path d="M2 8a6 6 0 0 1 10.2-4.3L11 5h4V1l-1.6 1.6A8 8 0 0 0 0 8h2zm12 0a6 6 0 0 1-10.2 4.3L5 11H1v4l1.6-1.6A8 8 0 0 0 16 8h-2z" fill="currentColor"/></svg>',
  config: '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/></svg>',
  del: '<svg width="13" height="13" viewBox="0 0 16 16" fill="none"><path d="M5 2V1a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v1h4v2H1V2h4zM2 6h12l-.8 9a1 1 0 0 1-1 .9H3.8a1 1 0 0 1-1-.9L2 6z" fill="currentColor"/></svg>',
};

// Server platforms (the server fetches via key/cookie). The rest (buff163/youpin) are live-only.
const SERVER_PLATFORMS = ['csfloat', 'dmarket', 'csmoney'];

// Effective default sync depth for a platform (for the gear placeholder): platform.days >
// default_days > 60. The per-instance override itself lives in inst.sync_days.
function effectiveSyncDays(cfg, platform) {
  const c = cfg || {};
  const pc = (c.platforms || {})[platform] || {};
  return pc.days || c.default_days || 60;
}

/** POST /api/sync/instance — sync a single server instance. full=true → hard sync. */
async function instSync(accountId, platform, instanceId, full) {
  const row = document.querySelector('[data-account-id="' + accountId + '"] [data-instance-id="' + instanceId + '"]');
  const btn = row ? row.querySelector('.acc-card__inst-sync') : null;
  if (btn && btn.classList.contains('is-syncing')) return;
  if (btn) btn.classList.add('is-syncing');
  try {
    const qs = '?account_id=' + encodeURIComponent(accountId) +
      '&platform=' + encodeURIComponent(platform) +
      '&instance_id=' + encodeURIComponent(instanceId) +
      (full ? '&full=1' : '');
    const resp = await fetch('/api/sync/instance' + qs, { method: 'POST', headers: apiHeaders() });
    if (resp.status === 409) { showToast('Instance sync already running', 'info'); startProgressPolling(); return; }
    if (!resp.ok) { const d = await resp.json().catch(() => ({})); throw new Error(d.error || 'HTTP ' + resp.status); }
    showToast(full ? 'Hard sync started' : 'Sync started', 'success');
    startProgressPolling();
  } catch (err) {
    console.error('[GWS] Instance sync error:', err);
    showToast('Sync error: ' + err.message, 'error');
    if (btn) btn.classList.remove('is-syncing');
  }
}

/** Live instance: trigger the GWS Helper extension (cookies never reach the server). */
function instHelperSync(accountId, platform, inst) {
  if (!helperBridge) {
    setInstProgress(accountId, inst.id, 'error', 'GWS Helper extension not found — update/configure it');
    showToast((PLATFORM_LABELS[platform] || platform) + ': extension bridge not found', 'info');
    return;
  }
  liveSyncLabels[platform] = inst.label || ''; // for the error hint (a different profile in the browser)
  liveSyncPending[platform] = { accountId, instanceId: inst.id };
  setInstProgress(accountId, inst.id, 'active', 'Sync requested via the extension…');
  window.dispatchEvent(new CustomEvent('gws-helper-sync', {
    detail: {
      platform,
      steam_id: (inst.identity && inst.identity.steam_id) || '',
      platform_user_id: (inst.identity && inst.identity.platform_user_id) || '',
    },
  }));
}

// Directly drives the instance's inline progress chip (for live sync via the extension,
// which isn't part of the shared /api/sync/progress polling). status: active|done|error.
function setInstProgress(accountId, instanceId, status, message) {
  const card = document.querySelector('[data-account-id="' + accountId + '"]');
  if (!card) return;
  const prog = card.querySelector('[data-inst-progress="' + instanceId + '"]');
  if (!prog) return;
  const row = card.querySelector('[data-instance-id="' + instanceId + '"]');
  const btn = row ? row.querySelector('.acc-card__inst-sync') : null;
  const msgEl = prog.querySelector('.acc-card__sync-message');
  const barEl = prog.querySelector('.acc-card__sync-bar');

  prog.classList.remove('acc-card__inst-progress--done', 'acc-card__inst-progress--error');
  prog.hidden = false;
  if (barEl) barEl.hidden = true;
  if (msgEl) msgEl.textContent = message;

  if (status === 'active') {
    if (btn) btn.classList.add('is-syncing');
  } else if (status === 'done') {
    prog.classList.add('acc-card__inst-progress--done');
    if (btn) btn.classList.remove('is-syncing');
    setTimeout(() => {
      prog.hidden = true;
      prog.classList.remove('acc-card__inst-progress--done');
    }, 3000);
  } else if (status === 'error') {
    prog.classList.add('acc-card__inst-progress--error');
    if (btn) btn.classList.remove('is-syncing');
  }
}

// Marketplace home page — clicking the marketplace name opens its site.
const PLATFORM_HOME_URL = {
  csfloat: 'https://csfloat.com',
  dmarket: 'https://dmarket.com',
  csmoney: 'https://cs.money',
  buff163: 'https://buff.163.com',
  youpin: 'https://www.youpin898.com',
};

function platformProfileURL(platform) {
  return PLATFORM_HOME_URL[platform] || null;
}

/** PUT /api/sync/instance-config — save the per-instance depth (days). */
async function saveInstDays(accountId, instanceId, rawValue) {
  const days = parseInt(rawValue, 10);
  const resp = await fetch('/api/sync/instance-config', {
    method: 'PUT',
    headers: apiHeaders('application/json'),
    body: JSON.stringify({ account_id: accountId, instance_id: instanceId, days: days > 0 ? days : null }),
  });
  if (!resp.ok) { const d = await resp.json().catch(() => ({})); throw new Error(d.error || 'HTTP ' + resp.status); }
}

// Builds a single instance row (+ inline settings panel + progress hook) and appends to rows.
// Returns the health failure reason (or null) for a separate error row.
function appendInstanceRow(rows, acc, platform, inst, idx, total, platformCount, cfg) {
  const isLive = inst.mode === 'live';
  const color = PLATFORM_COLORS[platform] || '#8fa89a';

  const row = document.createElement('div');
  row.className = 'acc-card__row';
  row.style.setProperty('--row-accent', color);
  row.setAttribute('data-instance-id', inst.id);
  row.setAttribute('data-platform', platform);

  // Name: platform (+ instance label / number if there are several) + live chip
  const nameCell = document.createElement('span');
  nameCell.className = 'acc-card__row-name';
  const dot = document.createElement('span');
  dot.className = 'acc-card__row-dot';
  nameCell.appendChild(dot);
  let label = PLATFORM_LABELS[platform] || platform;
  if (inst.label) label += ' · ' + inst.label;
  else if (total > 1) label += ' #' + (idx + 1);
  // The marketplace name is clickable if the platform has a profile link (like the steam id).
  const profileURL = platformProfileURL(platform);
  let nm;
  if (profileURL) {
    nm = document.createElement('a');
    nm.href = profileURL;
    nm.target = '_blank';
    nm.rel = 'noopener noreferrer';
    nm.title = 'Open profile on the marketplace';
    nm.addEventListener('click', (e) => e.stopPropagation());
  } else {
    nm = document.createElement('span');
  }
  nm.className = 'acc-card__row-label' + (profileURL ? ' acc-card__row-label--link' : '');
  nm.textContent = label;
  nameCell.appendChild(nm);
  row.appendChild(nameCell);

  // This instance's Steam
  const steamCell = document.createElement('div');
  steamCell.className = 'acc-card__row-steam';
  const sid = inst.identity && inst.identity.steam_id;
  if (sid) {
    steamCell.appendChild(steamProfileLink(sid));
  } else {
    const dash = document.createElement('span');
    dash.className = 'acc-card__row-nosteam';
    dash.textContent = '—';
    dash.title = 'Steam ID not linked yet — appears after the first sync';
    steamCell.appendChild(dash);
  }
  row.appendChild(steamCell);

  // This instance's last sync
  const syncCell = document.createElement('span');
  syncCell.className = 'acc-card__row-sync';
  if (inst.last_sync) {
    syncCell.textContent = formatRelativeTime(inst.last_sync);
    syncCell.title = 'Last sync: ' + new Date(inst.last_sync).toLocaleString();
  }
  row.appendChild(syncCell);

  // Platform count — shown on the platform's first instance (the DB doesn't split it by instance)
  const cnt = document.createElement('span');
  const n = idx === 0 ? platformCount : 0;
  cnt.className = 'acc-card__row-count' + (idx === 0 && n === 0 ? ' acc-card__row-count--zero' : '');
  cnt.textContent = idx === 0 ? fmtCount(n) : '';
  if (idx === 0) cnt.title = 'Platform records in DB: ' + fmtCount(n);
  row.appendChild(cnt);

  // This instance's health: just the error indicator (✗), lives in the actions cluster.
  const hh = (acc.health || {})[inst.id];
  let failError = null;
  let failMark = null;
  if (hh && !hh.ok) {
    failMark = document.createElement('span');
    failMark.className = 'acc-card__platform-health acc-card__platform-health--fail';
    failMark.textContent = '✗';
    const when = hh.checked_at ? ' (' + formatRelativeTime(hh.checked_at) + ')' : '';
    failMark.title = (hh.error || 'failing') + when;
    failError = (hh.error || 'failing').replace(/\s+/g, ' ').trim();
  }

  // Actions: [✗?] Sync + gear
  const act = document.createElement('span');
  act.className = 'acc-card__row-actions';
  if (failMark) act.appendChild(failMark);
  const syncBtn = document.createElement('button');
  syncBtn.className = 'acc-card__inst-btn acc-card__inst-sync';
  syncBtn.title = isLive ? 'Sync (via Helper)' : 'Sync';
  syncBtn.innerHTML = ICON.sync;
  const syncLabel = document.createElement('span');
  syncLabel.textContent = 'Sync';
  syncBtn.appendChild(syncLabel);
  syncBtn.addEventListener('click', (e) => {
    e.stopPropagation();
    if (isLive) instHelperSync(acc.id, platform, inst);
    else instSync(acc.id, platform, inst.id, false);
  });
  const gearBtn = document.createElement('button');
  gearBtn.className = 'acc-card__inst-btn acc-card__inst-gear';
  gearBtn.title = 'Instance sync settings';
  gearBtn.innerHTML = ICON.config;
  act.appendChild(syncBtn);
  act.appendChild(gearBtn);
  row.appendChild(act);

  rows.appendChild(row);

  // Inline instance settings panel (depth + hard sync)
  const panel = document.createElement('div');
  panel.className = 'acc-card__inst-cfg';
  panel.hidden = true;

  const daysWrap = document.createElement('label');
  daysWrap.className = 'acc-card__inst-cfg-field';
  const daysLbl = document.createElement('span');
  daysLbl.textContent = 'Sync depth, days';
  const daysInput = document.createElement('input');
  daysInput.type = 'number';
  daysInput.min = '1';
  daysInput.max = '3650';
  daysInput.className = 'acc-form-input acc-form-input--mono';
  daysInput.value = inst.sync_days || '';
  daysInput.placeholder = String(effectiveSyncDays(cfg, platform));
  daysWrap.appendChild(daysLbl);
  daysWrap.appendChild(daysInput);
  panel.appendChild(daysWrap);

  // Depth applies IMMEDIATELY on change (change = blur/Enter) — no "Save" button.
  const applyDays = async () => {
    try {
      await saveInstDays(acc.id, inst.id, daysInput.value);
      inst.sync_days = parseInt(daysInput.value, 10) > 0 ? parseInt(daysInput.value, 10) : undefined;
    } catch (err) {
      showToast('Failed to save depth: ' + err.message, 'error');
    }
  };
  daysInput.addEventListener('click', (e) => e.stopPropagation());
  daysInput.addEventListener('change', (e) => { e.stopPropagation(); applyDays(); });

  // Hard sync (server only): saves the entered depth and immediately runs a full re-sync.
  if (!isLive) {
    const cfgActions = document.createElement('div');
    cfgActions.className = 'acc-card__inst-cfg-actions';
    const hardBtn = document.createElement('button');
    hardBtn.className = 'acc-card__inst-hard';
    hardBtn.textContent = 'Hard sync';
    hardBtn.title = 'Save the depth and run a full re-sync (ignores the cursor)';
    hardBtn.addEventListener('click', async (e) => {
      e.stopPropagation();
      panel.hidden = true;
      await applyDays();
      instSync(acc.id, platform, inst.id, true);
    });
    cfgActions.appendChild(hardBtn);
    panel.appendChild(cfgActions);
  }

  gearBtn.addEventListener('click', (e) => {
    e.stopPropagation();
    panel.hidden = !panel.hidden;
  });

  rows.appendChild(panel);

  // This instance's inline progress hook
  const prog = document.createElement('div');
  prog.className = 'acc-card__inst-progress';
  prog.setAttribute('data-inst-progress', inst.id);
  prog.hidden = true;
  const progMsg = document.createElement('div');
  progMsg.className = 'acc-card__sync-message';
  const progBar = document.createElement('div');
  progBar.className = 'acc-card__sync-bar';
  progBar.hidden = true;
  const progFill = document.createElement('div');
  progFill.className = 'acc-card__sync-bar-fill';
  progBar.appendChild(progFill);
  prog.appendChild(progMsg);
  prog.appendChild(progBar);
  rows.appendChild(prog);

  return failError ? { platform, label, error: failError } : null;
}

function createAccountCard(acc, index) {
  const platforms = acc.platforms || [];
  const accent = PLATFORM_COLORS[platforms[0] || 'csfloat'] || '#8fa89a';
  const masked = acc.masked_credentials || {};
  const counts = acc.skin_counts || {};

  const card = document.createElement('article');
  card.className = 'acc-card';
  card.setAttribute('role', 'listitem');
  card.setAttribute('data-account-id', acc.id);
  card.style.setProperty('--card-accent', accent);

  /* --- Header: name + id on the left, total on the right --- */
  const head = document.createElement('div');
  head.className = 'acc-card__head';

  const identity = document.createElement('div');
  identity.className = 'acc-card__identity';
  const nameEl = document.createElement('h3');
  nameEl.className = 'acc-card__name';
  nameEl.textContent = acc.name || 'Unnamed';
  nameEl.title = acc.name || '';
  const idEl = document.createElement('span');
  idEl.className = 'acc-card__id';
  idEl.textContent = shortAccountId(acc.id);
  idEl.title = acc.id;
  const topRow = document.createElement('div');
  topRow.className = 'acc-card__identity-top';
  topRow.appendChild(nameEl);
  topRow.appendChild(idEl);
  identity.appendChild(topRow);

  // Line under name+id: total buy / sell amounts (as parsed, before fees).
  const money = document.createElement('div');
  money.className = 'acc-card__money';
  const fmtUsd = (c) => '$' + (Math.round(c) / 100).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
  const boughtEl = document.createElement('span');
  boughtEl.className = 'acc-card__money-buy';
  boughtEl.textContent = 'Buy ' + fmtUsd(acc.total_bought || 0);
  boughtEl.title = 'Total buys (as parsed, before fees)';
  const soldEl = document.createElement('span');
  soldEl.className = 'acc-card__money-sell';
  soldEl.textContent = 'Sell ' + fmtUsd(acc.total_sold || 0);
  soldEl.title = 'Total sells (as parsed, before fees)';
  money.appendChild(boughtEl);
  money.appendChild(soldEl);
  identity.appendChild(money);

  // Account avatar (first one found across instances — a Steam avatar, captured at sync) +
  // name/id grouped on the left. Avatar with an animated ring.
  const headLeft = document.createElement('div');
  headLeft.className = 'acc-card__head-left';
  let avatarUrl = '';
  for (const p of platforms) {
    for (const i of (masked[p] || [])) {
      if (i.identity && i.identity.avatar) { avatarUrl = i.identity.avatar; break; }
    }
    if (avatarUrl) break;
  }
  if (avatarUrl) {
    const av = document.createElement('div');
    av.className = 'acc-card__avatar';
    const img = document.createElement('img');
    img.src = avatarUrl;
    img.alt = '';
    img.loading = 'lazy';
    img.referrerPolicy = 'no-referrer';
    img.onerror = () => av.remove();
    av.appendChild(img);
    headLeft.appendChild(av);
  }
  headLeft.appendChild(identity);
  head.appendChild(headLeft);

  const total = platforms.reduce((s, p) => s + (counts[p] || 0), 0);
  const totalEl = document.createElement('div');
  totalEl.className = 'acc-card__total';
  const totalValue = document.createElement('span');
  totalValue.className = 'acc-card__total-value';
  totalValue.textContent = fmtCount(total);
  const totalLabel = document.createElement('span');
  totalLabel.className = 'acc-card__total-label';
  totalLabel.textContent = 'parsed';
  if (acc.trade_count > 0) totalEl.title = '+' + acc.trade_count + ' since the last sync';
  totalEl.appendChild(totalValue);
  totalEl.appendChild(totalLabel);
  head.appendChild(totalEl);
  card.appendChild(head);

  /* --- Ledger: one row = one instance. Columns [name][steam][sync][count][status][actions].
         Each instance has its own Sync button and gear (depth + hard sync). --- */
  const rows = document.createElement('div');
  rows.className = 'acc-card__rows';
  const errors = [];

  const cfg = acc.sync_config || {};
  for (const p of platforms) {
    const insts = masked[p] || [];
    const platformCount = counts[p] || 0;
    insts.forEach((inst, idx) => {
      const fail = appendInstanceRow(rows, acc, p, inst, idx, insts.length, platformCount, cfg);
      if (fail) errors.push(fail);
    });
  }

  // Full failure reasons — as separate rows, so they don't break the column grid
  for (const e of errors) {
    const line = document.createElement('div');
    line.className = 'acc-card__row-error';
    line.textContent = '✗ ' + (PLATFORM_LABELS[e.platform] || e.platform) + ' — ' + e.error;
    rows.appendChild(line);
  }

  card.appendChild(rows);

  /* --- Footer toolbar — ALWAYS visible --- */
  const footer = document.createElement('div');
  footer.className = 'acc-card__footer';
  const actions = document.createElement('div');
  actions.className = 'acc-card__actions';

  const toolBtn = (variant, icon, label, title, onClick) => {
    const b = document.createElement('button');
    b.className = 'acc-card__action-btn acc-card__action-btn--' + variant;
    b.title = title;
    b.innerHTML = icon;
    const s = document.createElement('span');
    s.textContent = label;
    b.appendChild(s);
    b.addEventListener('click', (e) => { e.stopPropagation(); onClick(); });
    return b;
  };

  // Sync is now per-instance (buttons in the rows). The footer only has Edit/Delete.
  actions.appendChild(toolBtn('edit', ICON.edit, 'Edit', 'Edit account', () => handleEdit(acc)));
  actions.appendChild(toolBtn('delete', ICON.del, 'Delete', 'Delete account', () => handleDelete(acc.id, acc.name)));

  footer.appendChild(actions);
  card.appendChild(footer);

  return card;
}


/* --- Loading state -------------------------------------------- */
function showLoading() {
  accountGrid.style.display = 'none';
  emptyState.style.display = 'none';
  skeletonGrid.style.display = '';
}

function hideLoading() {
  skeletonGrid.style.display = 'none';
}


/* --- Delete account ------------------------------------------- */
async function handleDelete(id, name) {
  if (!confirm('Delete account "' + (name || id) + '"? This cannot be undone.')) {
    return;
  }

  try {
    await deleteAccount(id);
    showToast('Account deleted', 'success');
    await loadAccounts();
  } catch (err) {
    console.error('[GWS] Delete error:', err);
    showToast('Delete failed: ' + err.message, 'error');
  }
}


/* --- Sync: progress polling (per-instance sync — see instSync/instHelperSync) --- */

function startProgressPolling() {
  if (progressInterval) return;
  pollProgress();
  progressInterval = setInterval(pollProgress, 2000);
}

function stopProgressPolling() {
  if (progressInterval) {
    clearInterval(progressInterval);
    progressInterval = null;
  }
}

async function pollProgress() {
  try {
    const resp = await fetch('/api/sync/progress', {
      headers: apiHeaders(),
    });

    if (!resp.ok) return;

    const json = await resp.json();
    const progressMap = json.data?.progress || {};
    updateCardProgress(progressMap);
  } catch (err) {
    console.error('[GWS] Progress poll error:', err);
  }
}

function updateCardProgress(progressMap) {
  const entries = Object.values(progressMap);

  if (entries.length === 0) {
    stopProgressPolling();
    return;
  }

  let activeCount = 0;

  for (const entry of entries) {
    const card = document.querySelector('[data-account-id="' + entry.account_id + '"]');
    if (!card || !entry.instance_id) continue;

    const prog = card.querySelector('[data-inst-progress="' + entry.instance_id + '"]');
    if (!prog) continue;
    const row = card.querySelector('[data-instance-id="' + entry.instance_id + '"]');
    const syncBtn = row ? row.querySelector('.acc-card__inst-sync') : null;

    const msgEl = prog.querySelector('.acc-card__sync-message');
    const barEl = prog.querySelector('.acc-card__sync-bar');
    const fillEl = prog.querySelector('.acc-card__sync-bar-fill');

    prog.classList.remove('acc-card__inst-progress--done', 'acc-card__inst-progress--error');

    if (entry.status === 'fetching' || entry.status === 'saving') {
      activeCount++;
      prog.hidden = false;
      msgEl.textContent = entry.message || 'Syncing...';

      if (entry.total > 0) {
        barEl.hidden = false;
        const pct = Math.min(100, Math.round((entry.current / entry.total) * 100));
        fillEl.style.width = pct + '%';
      } else {
        barEl.hidden = true;
      }

      if (syncBtn) syncBtn.classList.add('is-syncing');

    } else if (entry.status === 'done') {
      prog.hidden = false;
      prog.classList.add('acc-card__inst-progress--done');
      msgEl.textContent = entry.message || 'Done';
      barEl.hidden = true;

      if (syncBtn) syncBtn.classList.remove('is-syncing');

      setTimeout(() => {
        prog.hidden = true;
        prog.classList.remove('acc-card__inst-progress--done');
      }, 3000);

    } else if (entry.status === 'error') {
      prog.hidden = false;
      prog.classList.add('acc-card__inst-progress--error');
      msgEl.textContent = entry.message || 'Error';
      barEl.hidden = true;

      if (syncBtn) syncBtn.classList.remove('is-syncing');
    }
  }

  if (activeCount === 0) {
    stopProgressPolling();
    loadAccounts();
  }
}


/* --- Modal: Add/Edit Account ---------------------------------- */
function showAddModal() {
  // Restore the add draft if it was closed accidentally
  if (modalDraft && modalDraft.editingAccount === null) {
    restoreModalDraft(modalDraft);
    showToast('Restored unsaved draft', 'info');
  } else {
    resetAddForm();
  }
  addModal.hidden = false;
  document.body.style.overflow = 'hidden';
  requestAnimationFrame(() => {
    accNameInput.focus();
  });
}

// hideAddModal({discard:true}) — drop the draft (explicit Cancel / successful submit).
// Without the flag, the close is treated as accidental: data is kept in the in-memory draft.
function hideAddModal(opts) {
  if (opts && opts.discard) {
    modalDraft = null;
  } else if (formHasContent()) {
    modalDraft = snapshotForm();
  }
  addModal.hidden = true;
  document.body.style.overflow = '';
}

// Snapshot of the current form state (deep copy — instState is mutable)
function snapshotForm() {
  return {
    editingAccount: editingAccount,
    name: accNameInput.value,
    proxy: accProxyInput.value,
    inst: structuredClone(instState),
  };
}

// Whether the form has any input (to avoid creating empty drafts)
function formHasContent() {
  if (accNameInput.value.trim() || accProxyInput.value.trim()) return true;
  for (const insts of Object.values(instState)) {
    for (const i of insts) {
      if ((i.label || '').trim() || (i.proxy || '').trim()) return true;
      if (Object.values(i.values).some((v) => (v || '').trim())) return true;
    }
  }
  return false;
}

// Restore the form from a draft
function restoreModalDraft(draft) {
  editingAccount = draft.editingAccount;
  addFormError.hidden = true;
  addFormError.textContent = '';

  instState = structuredClone(draft.inst);
  // instSeq must exceed all restored uids, or new blocks will collide
  for (const insts of Object.values(instState)) {
    for (const i of insts) {
      if (i.uid > instSeq) instSeq = i.uid;
    }
  }

  accNameInput.value = draft.name;
  accProxyInput.value = draft.proxy;

  if (editingAccount) {
    addModalTitle.textContent = 'Edit Account';
    addSubmitBtn.textContent = 'Save Changes';
    credsHint.textContent = 'Leave fields empty to keep current credentials';
  } else {
    addModalTitle.textContent = 'Add Account';
    addSubmitBtn.textContent = 'Add Account';
    credsHint.textContent = 'Fill in credentials for at least one platform';
  }

  renderAllInstances();
  setActivePlatform('csfloat');
  updatePanelStatuses();
  validateAddForm();
}

/* --- Sync config: per-instance (see appendInstanceRow / saveInstDays).
   The old per-account modal was removed — depth and hard sync now live in the instance row. --- */

function resetAddForm() {
  addForm.reset();
  editingAccount = null;
  addSubmitBtn.disabled = true;
  addFormError.hidden = true;
  addFormError.textContent = '';

  // Restore add mode
  addModalTitle.textContent = 'Add Account';
  addSubmitBtn.textContent = 'Add Account';
  credsHint.textContent = 'Fill in credentials for at least one platform';

  // Fresh instance state: one empty block per platform
  resetInstState();
  renderAllInstances();

  // Default active platform — the first
  setActivePlatform('csfloat');

  updatePanelStatuses();
}

/** Form validation: at least 1 platform filled + a name */
function validateAddForm() {
  if (!accNameInput.value.trim()) {
    addSubmitBtn.disabled = true;
    return;
  }

  // In edit mode — a name is enough (credentials optional)
  if (editingAccount) {
    addSubmitBtn.disabled = false;
    return;
  }

  // Add mode: at least 1 platform fully filled
  if (!hasAnyPlatformFilled()) {
    addSubmitBtn.disabled = true;
    return;
  }

  // Proxy: every server instance must have an effective proxy (account-level or its own)
  if (missingProxy()) {
    addSubmitBtn.disabled = true;
    return;
  }

  addSubmitBtn.disabled = false;
}

/* --- Credential instances engine -------------------------------- */
// Each platform can have several credential instances (different keys/cookies).
// instance: { uid, id (server-side, ''=new), label, values:{}, masked:{}|null }

const PLATFORM_FIELDS = {
  csfloat: [
    { key: 'api_key', label: 'API Key', kind: 'text', placeholder: 'CSFloat API key' },
  ],
  dmarket: [
    { key: 'public_key', label: 'Public Key', kind: 'text', placeholder: 'ED25519 public key' },
    { key: 'private_key', label: 'Private Key', kind: 'password', placeholder: 'ED25519 private key' },
  ],
  csmoney: [
    { key: 'cookie', label: 'Cookie', kind: 'cookie', placeholder: 'Paste the cookie string — we parse it automatically' },
    { key: 'user_agent', label: 'User Agent', kind: 'text', placeholder: 'Browser user agent string', hint: '(filled from this browser)' },
  ],
  buff163: [
    { key: 'cookie', label: 'Cookie', kind: 'cookie', placeholder: 'Paste the cookie string' },
  ],
};

let instSeq = 0;
let instState = { csfloat: [], dmarket: [], csmoney: [], buff163: [] };

function newInstance(platform) {
  const inst = { uid: ++instSeq, id: '', label: '', proxy: '', proxyOn: false, values: {}, masked: null, check: null };
  // CS.Money: pre-fill the UA from the current browser (relevant if the cookie comes from here too)
  if (platform === 'csmoney' && !editingAccount) {
    inst.values.user_agent = navigator.userAgent;
  }
  return inst;
}

function resetInstState() {
  instState = { csfloat: [], dmarket: [], csmoney: [], buff163: [] };
  for (const p of Object.keys(instState)) {
    instState[p].push(newInstance(p));
  }
}

function findInst(platform, uid) {
  return instState[platform]?.find((i) => i.uid === Number(uid));
}

/** Is the instance fully filled with entered values? */
function instComplete(platform, inst) {
  return PLATFORM_FIELDS[platform].every((f) => (inst.values[f.key] || '').trim());
}

/** Render a platform's instance blocks */
// --- Move an instance between accounts (merge/split) ---

function toggleMoveMenu(btn, platform, uid) {
  const inst = findInst(platform, Number(uid));
  if (!inst || !inst.id) return;
  const block = btn.closest('.acc-inst');
  if (!block) return;
  const existing = block.querySelector('.acc-inst__move-menu');
  if (existing) { existing.remove(); return; }

  const menu = document.createElement('div');
  menu.className = 'acc-inst__move-menu';

  const title = document.createElement('div');
  title.className = 'acc-inst__move-title';
  title.textContent = 'Move instance to:';
  menu.appendChild(title);

  for (const a of accounts) {
    if (a.id === editingAccount.id) continue;
    const opt = document.createElement('button');
    opt.type = 'button';
    opt.className = 'acc-inst__move-opt';
    opt.textContent = (a.name || 'Unnamed') + '  ' + shortAccountId(a.id);
    opt.addEventListener('click', () => doMoveInstance(inst.id, a.id));
    menu.appendChild(opt);
  }

  const newOpt = document.createElement('button');
  newOpt.type = 'button';
  newOpt.className = 'acc-inst__move-opt acc-inst__move-opt--new';
  newOpt.textContent = '+ Into a new separate account';
  newOpt.addEventListener('click', () => doMoveInstance(inst.id, ''));
  menu.appendChild(newOpt);

  // Right under the instance header
  block.insertBefore(menu, block.children[1] || null);
}

async function doMoveInstance(instanceID, toAccountID) {
  try {
    const resp = await fetch('/api/accounts/move-instance', {
      method: 'POST',
      headers: apiHeaders('application/json'),
      body: JSON.stringify({
        from_account_id: editingAccount.id,
        instance_id: instanceID,
        to_account_id: toAccountID || '',
      }),
    });
    const j = await resp.json().catch(() => ({}));
    if (!resp.ok) throw new Error((j && j.error) || 'HTTP ' + resp.status);
    const d = (j && j.data) || j;
    let msg = 'Instance moved → "' + (d.to_account_name || '?') + '"';
    if (d.records_moved > 0) msg += ' (+' + fmtCount(d.records_moved) + ' records)';
    if (d.records_stayed) msg += ' · records stayed at the source (multiple platform instances)';
    if (d.source_deleted) msg += ' · empty account deleted';
    showToast(msg, 'success');
    hideAddModal({ discard: true }); // account structure changed — the draft is stale
    await loadAccounts();
  } catch (e) {
    showToast('Move: ' + e.message, 'error');
  }
}

function renderInstances(platform) {
  const list = document.getElementById('inst-list-' + platform);
  if (!list) return;
  list.textContent = '';

  const insts = instState[platform];
  insts.forEach((inst, idx) => {
    const isLiveInst = !!(inst.masked && inst.masked.mode === 'live');

    const block = document.createElement('div');
    block.className = 'acc-inst' + (isLiveInst ? ' acc-inst--live' : '');
    block.dataset.uid = inst.uid;

    // Header: number/label + actions
    const head = document.createElement('div');
    head.className = 'acc-inst__head';

    const labelInput = document.createElement('input');
    labelInput.type = 'text';
    labelInput.className = 'acc-inst__label';
    labelInput.placeholder = insts.length > 1 ? 'label (e.g. main / alt)' : 'label (optional)';
    // For a live instance the name comes from the import token (resolved via token_id → label snapshot),
    // and goes straight into this field — there's no separate puzzle row anymore.
    const liveTokId = isLiveInst && inst.masked ? inst.masked.token_id : '';
    labelInput.value = inst.label
      || (liveTokId && _tokenLabels[liveTokId])
      || (isLiveInst && inst.masked && inst.masked.label)
      || '';
    labelInput.dataset.uid = inst.uid;
    labelInput.dataset.role = 'label';
    labelInput.dataset.platform = platform;
    head.appendChild(labelInput);

    if (inst.masked) {
      const savedMark = document.createElement('span');
      savedMark.className = 'acc-inst__saved';
      savedMark.textContent = isLiveInst ? '✓ Helper' : 'saved';
      if (isLiveInst) savedMark.style.color = '#10b981';
      head.appendChild(savedMark);

      // THIS instance's last sync
      if (inst.masked.last_sync) {
        const syncMark = document.createElement('span');
        syncMark.className = 'acc-inst__sync';
        syncMark.textContent = 'synced ' + formatRelativeTime(inst.masked.last_sync);
        syncMark.title = new Date(inst.masked.last_sync).toLocaleString();
        head.appendChild(syncMark);
      }
    }

    // Check — only for server platforms with manual credentials (csfloat/dmarket).
    // buff/csmoney credentials aren't entered manually (synced via extension) — no buttons.
    if ((platform === 'csfloat' || platform === 'dmarket') && !isLiveInst) {
      const checkBtn = document.createElement('button');
      checkBtn.type = 'button';
      checkBtn.className = 'acc-btn acc-btn--tiny acc-check-btn';
      checkBtn.textContent = 'Check';
      checkBtn.dataset.action = 'check';
      checkBtn.dataset.uid = inst.uid;
      checkBtn.dataset.platform = platform;
      head.appendChild(checkBtn);
    }

    // Move an instance to another account / split into a new one (saved only, in edit)
    if (editingAccount && inst.masked && inst.id) {
      const moveBtn = document.createElement('button');
      moveBtn.type = 'button';
      moveBtn.className = 'acc-btn acc-btn--tiny acc-inst__move';
      moveBtn.textContent = '⇄ Move';
      moveBtn.title = 'Move the instance to another account or split it into a new one';
      moveBtn.dataset.action = 'move';
      moveBtn.dataset.uid = inst.uid;
      moveBtn.dataset.platform = platform;
      head.appendChild(moveBtn);
    }

    if (insts.length > 1 || inst.masked) {
      const removeBtn = document.createElement('button');
      removeBtn.type = 'button';
      removeBtn.className = 'acc-btn acc-btn--tiny acc-inst__remove';
      removeBtn.textContent = '✕';
      removeBtn.title = 'Remove these credentials';
      removeBtn.dataset.action = 'remove';
      removeBtn.dataset.uid = inst.uid;
      removeBtn.dataset.platform = platform;
      head.appendChild(removeBtn);
    }

    block.appendChild(head);

    // LIVE instance (synced via extension): read-only identity, no cookie/proxy.
    if (isLiveInst) {
      const id = (inst.masked && inst.masked.identity) || {};
      const idCard = document.createElement('div');
      idCard.className = 'acc-live-card';

      // The import-token name goes into the "label" field at the top (see labelInput), no separate row.
      const title = document.createElement('div');
      title.className = 'acc-live-card__title';
      title.textContent = '✓ Synced via GWS Helper';
      idCard.appendChild(title);

      const who = document.createElement('div');
      who.className = 'acc-live-card__identity';
      if (id.nickname) {
        const nick = document.createElement('span');
        nick.className = 'acc-live-card__nick';
        nick.textContent = id.nickname;
        who.appendChild(nick);
      }
      if (id.steam_id) {
        who.appendChild(steamProfileLink(id.steam_id));
      } else {
        const dash = document.createElement('span');
        dash.className = 'acc-live-card__dim';
        dash.textContent = 'Steam —';
        who.appendChild(dash);
      }
      idCard.appendChild(who);

      block.appendChild(idCard);
      list.appendChild(block);
      return; // live has no fields/proxy/Check
    }

    // buff/csmoney (not synced yet): cookies are NOT entered manually — only via the GWS Helper extension.
    if (platform === 'buff163' || platform === 'csmoney') {
      const note = document.createElement('div');
      note.className = 'acc-helper-note';
      const a = document.createElement('div');
      a.className = 'acc-helper-note__title';
      a.textContent = '🧩 Synced via the GWS Helper extension';
      const b = document.createElement('div');
      b.className = 'acc-helper-note__text';
      b.innerHTML = 'No need to enter cookies. Open the extension popup → <b>Detect</b> → <b>Sync</b>. The account is linked by Steam ID, cookies stay in the browser. After syncing, the linked Steam identity will appear here.';
      note.appendChild(a);
      note.appendChild(b);
      block.appendChild(note);
      list.appendChild(block);
      return;
    }

    // SERVER instance (csfloat/dmarket): credential fields
    for (const f of PLATFORM_FIELDS[platform]) {
      const group = document.createElement('div');
      group.className = 'acc-form-group';

      const label = document.createElement('label');
      label.className = 'acc-form-label';
      label.textContent = f.label + ' ';
      if (f.hint) {
        const hintSpan = document.createElement('span');
        hintSpan.className = 'acc-form-hint';
        hintSpan.textContent = f.hint;
        label.appendChild(hintSpan);
      }
      group.appendChild(label);

      let input;
      if (f.kind === 'cookie') {
        input = document.createElement('textarea');
        input.rows = 3;
        input.className = 'acc-form-input acc-form-input--mono acc-form-textarea';
        input.dataset.kind = 'cookie';
      } else {
        input = document.createElement('input');
        input.type = f.kind === 'password' ? 'password' : 'text';
        input.className = 'acc-form-input acc-form-input--mono';
        input.autocomplete = 'off';
      }
      input.dataset.uid = inst.uid;
      input.dataset.field = f.key;
      input.dataset.platform = platform;
      input.value = inst.values[f.key] || '';
      input.placeholder = inst.masked?.fields?.[f.key]
        ? inst.masked.fields[f.key] + ' — leave empty to keep'
        : f.placeholder;
      group.appendChild(input);

      if (f.kind === 'cookie') {
        const hint = document.createElement('p');
        hint.className = 'acc-paste-hint';
        hint.id = 'paste-hint-' + inst.uid;
        hint.hidden = true;
        group.appendChild(hint);
      }

      block.appendChild(group);
    }

    // Proxy override behind a toggle (server-synced; Buff163 syncs via the extension — no server proxy).
    if (platform !== 'buff163') {
      const toggle = document.createElement('label');
      toggle.className = 'acc-inst__toggle';
      const cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.checked = !!inst.proxyOn;
      cb.dataset.uid = inst.uid;
      cb.dataset.role = 'proxy-toggle';
      cb.dataset.platform = platform;
      const txt = document.createElement('span');
      txt.textContent = 'Custom proxy for this instance';
      toggle.appendChild(cb);
      toggle.appendChild(txt);
      block.appendChild(toggle);

      const pgroup = document.createElement('div');
      pgroup.className = 'acc-form-group';
      pgroup.dataset.proxyGroup = inst.uid;
      pgroup.hidden = !inst.proxyOn;

      const pinput = document.createElement('input');
      pinput.type = 'text';
      pinput.className = 'acc-form-input acc-form-input--mono';
      pinput.autocomplete = 'off';
      pinput.dataset.uid = inst.uid;
      pinput.dataset.role = 'proxy';
      pinput.dataset.platform = platform;
      pinput.value = inst.proxy || '';
      pinput.placeholder = 'socks5://user:pass@host:port';
      pgroup.appendChild(pinput);
      block.appendChild(pgroup);
    }

    // Check result
    const result = document.createElement('div');
    result.className = 'acc-check-result';
    result.id = 'check-result-' + inst.uid;
    result.hidden = true;
    block.appendChild(result);

    list.appendChild(block);
  });
}

function renderAllInstances() {
  for (const p of Object.keys(instState)) {
    renderInstances(p);
  }
}

/** Any filled server-synced platforms (which require a proxy) */
/** Any server instance without an effective proxy (mirrors backend MissingProxy) */
function missingProxy() {
  if (accProxyInput.value.trim()) return false; // the account-level proxy covers everyone
  const creds = gatherCredentials();
  for (const p of ['csfloat', 'dmarket', 'csmoney']) {
    for (const e of (creds[p] || [])) {
      if (!(e.proxy || '').trim()) return true;
    }
  }
  return false;
}

/** Checks whether at least one platform is fully filled */
function hasAnyPlatformFilled() {
  return Object.keys(gatherCredentials()).length > 0;
}

/** Gather credentials → { csfloat: [{...}], dmarket: [{...}] }.
 *  Filled instance → values; untouched saved one → {id} (keep);
 *  empty new one → skipped. */
function gatherCredentials() {
  const platforms = {};
  for (const [p, insts] of Object.entries(instState)) {
    const out = [];
    for (const inst of insts) {
      const proxy = (inst.proxy || '').trim();
      if (instComplete(p, inst)) {
        const entry = {};
        if (inst.id) entry.id = inst.id;
        if (inst.label.trim()) entry.label = inst.label.trim();
        if (proxy) entry.proxy = proxy;
        for (const f of PLATFORM_FIELDS[p]) {
          entry[f.key] = inst.values[f.key].trim();
        }
        out.push(entry);
      } else if (inst.masked && inst.id) {
        // keep instance: leave credentials untouched, but send current label/proxy (editable/clearable)
        out.push({ id: inst.id, label: inst.label.trim(), proxy: proxy });
      }
    }
    if (out.length > 0) platforms[p] = out;
  }
  // Account platforms without a UI panel (youpin — live-only, managed by the extension) don't end up
  // in instState. Without pass-through, the server's resolve would treat their absence as a delete and
  // drop the live instance. Keep them as {id}. Platforms with a panel (even emptied) are left alone —
  // their explicit absence = the user deliberately removed them.
  if (editingAccount && editingAccount.masked_credentials) {
    for (const [p, insts] of Object.entries(editingAccount.masked_credentials)) {
      if (platforms[p] || instState[p]) continue;
      const keep = (insts || []).filter((i) => i.id).map((i) => ({ id: i.id, label: i.label || '', proxy: i.proxy || '' }));
      if (keep.length) platforms[p] = keep;
    }
  }
  return platforms;
}


/* --- Smart cookie paste ---------------------------------------- */
// Accepts anything: a raw cookie string, a "Cookie: ..." header,
// or "Copy as cURL" from DevTools. Returns {cookie, userAgent, source}.
function parseCookiePaste(text) {
  const trimmed = text.trim();

  // "Copy as cURL" (bash and cmd variants): -H 'cookie: ...' / -H "cookie: ..." / --header
  if (/^curl\s/i.test(trimmed)) {
    let cookie = '';
    let userAgent = '';
    const headerRe = /(?:-H|--header)\s+(['"])([\s\S]*?)\1/g;
    let m;
    while ((m = headerRe.exec(trimmed)) !== null) {
      const header = m[2];
      const colon = header.indexOf(':');
      if (colon === -1) continue;
      const name = header.slice(0, colon).trim().toLowerCase();
      const value = header.slice(colon + 1).trim();
      if (name === 'cookie') cookie = value;
      if (name === 'user-agent') userAgent = value;
    }
    // curl -b 'cookie' variant
    if (!cookie) {
      const b = trimmed.match(/(?:-b|--cookie)\s+(['"])([\s\S]*?)\1/);
      if (b) cookie = b[2].trim();
    }
    return { cookie, userAgent, source: 'curl' };
  }

  // A full "Cookie: ..." header
  if (/^cookie\s*:/i.test(trimmed)) {
    return { cookie: trimmed.replace(/^cookie\s*:/i, '').trim(), userAgent: '', source: 'header' };
  }

  // Raw cookie string
  return { cookie: trimmed, userAgent: '', source: 'raw' };
}

// Smart paste — delegated: works for any instance's cookie field
function handleSmartPaste(e) {
  const target = e.target;
  if (!target.matches('textarea[data-kind="cookie"]')) return;

  const text = (e.clipboardData || window.clipboardData)?.getData('text') || '';
  if (!text.trim()) return;

  const parsed = parseCookiePaste(text);
  if (!parsed.cookie) return; // not recognized — leave the paste as-is

  e.preventDefault();
  const platform = target.dataset.platform;
  const uid = target.dataset.uid;
  const inst = findInst(platform, uid);
  if (!inst) return;

  target.value = parsed.cookie;
  inst.values.cookie = parsed.cookie;
  inst.check = null; // new cookies — the previous check is stale

  const pairs = parsed.cookie.split(';').filter((p) => p.includes('=')).length;
  let msg = '✓ Cookie recognized (' + pairs + ')';

  // For CS.Money — pick up the User-Agent from cURL, otherwise from the current browser
  if (platform === 'csmoney') {
    const uaInput = document.querySelector('input[data-uid="' + uid + '"][data-field="user_agent"]');
    if (parsed.userAgent) {
      inst.values.user_agent = parsed.userAgent;
      if (uaInput) uaInput.value = parsed.userAgent;
      msg += ', User-Agent extracted from cURL';
    } else if (!(inst.values.user_agent || '').trim()) {
      inst.values.user_agent = navigator.userAgent;
      if (uaInput) uaInput.value = navigator.userAgent;
      msg += ', User-Agent taken from this browser';
    }
  }

  const hint = document.getElementById('paste-hint-' + uid);
  if (hint) {
    hint.textContent = msg;
    hint.hidden = false;
    hint.classList.remove('acc-paste-hint--fail');
  }
  validateAddForm();
  updateSideStatuses();

  // Auto-validate: immediately check the pasted cookie — instant verdict
  // (works/expired 403/rate-limit 429/needs proxy), instead of silently saving a broken one.
  const checkBtn = document.querySelector('button[data-action="check"][data-uid="' + uid + '"]');
  if (checkBtn) {
    handleCheckInstance(platform, uid, checkBtn);
  }
}

/* --- Live credential check (per instance) ----------------------- */
function renderInstCheckResult(uid, status, message) {
  const resultEl = document.getElementById('check-result-' + uid);
  if (resultEl) {
    resultEl.hidden = false;
    resultEl.className = 'acc-check-result acc-check-result--' + status;
    resultEl.textContent = message;
  }
}

async function handleCheckInstance(platform, uid, btn) {
  const inst = findInst(platform, uid);
  if (!inst) return;

  let entry = null;
  if (instComplete(platform, inst)) {
    entry = {};
    if (inst.id) entry.id = inst.id;
    for (const f of PLATFORM_FIELDS[platform]) {
      entry[f.key] = inst.values[f.key].trim();
    }
  } else if (inst.masked && inst.id) {
    entry = { id: inst.id }; // the server will use the saved credentials
  } else {
    renderInstCheckResult(uid, 'fail', 'Fill in the fields');
    return;
  }

  const body = { platforms: { [platform]: [entry] } };
  if (editingAccount) body.account_id = editingAccount.id;
  const proxy = accProxyInput.value.trim();
  if (proxy) body.proxy = proxy;

  const origText = btn ? btn.textContent : '';
  if (btn) { btn.disabled = true; btn.textContent = 'Checking...'; }
  renderInstCheckResult(uid, 'pending', 'Checking...');
  inst.check = 'pending';
  updateSideStatuses();

  try {
    const resp = await fetch(API_BASE + '/test', {
      method: 'POST',
      headers: apiHeaders('application/json'),
      credentials: 'same-origin',
      body: JSON.stringify(body),
    });
    const json = await resp.json().catch(() => ({}));
    if (!resp.ok) throw new Error(json.error || 'HTTP ' + resp.status);

    // Result key: instance id, or platform-0 (single instance without an id)
    const results = json.data?.results || json.results || {};
    const res = results[entry.id || ''] || results[platform + '-0'] || Object.values(results)[0];
    if (!res) throw new Error('no result');

    if (res.status === 'ok') {
      inst.check = 'ok';
      renderInstCheckResult(uid, 'ok', '✓ Works' + (res.detail ? ' · ' + res.detail : ''));
    } else if (res.status === 'unknown') {
      inst.check = 'unknown';
      renderInstCheckResult(uid, 'unknown', res.detail || 'Checked via the extension at sync time');
    } else {
      inst.check = 'fail';
      renderInstCheckResult(uid, 'fail', '✗ ' + (res.error || 'not working'));
    }
  } catch (err) {
    inst.check = 'fail';
    renderInstCheckResult(uid, 'fail', '✗ ' + err.message);
  } finally {
    if (btn) { btn.disabled = false; btn.textContent = origText; }
    updateSideStatuses();
  }
}

// Background check after adding an account — health shows up on the card
async function backgroundHealthCheck(accountId) {
  try {
    await fetch(API_BASE + '/test', {
      method: 'POST',
      headers: apiHeaders('application/json'),
      credentials: 'same-origin',
      body: JSON.stringify({ account_id: accountId, platforms: {} }),
    });
    await loadAccounts();
  } catch (e) { /* not critical */ }
}

/** Update the status indicator on each panel (for edit mode) */
// inst.check health seeding happens in handleEdit; here we just redraw the sidebar.
function updatePanelStatuses() {
  updateSideStatuses();
}

async function handleAddSubmit(e) {
  e.preventDefault();
  if (addSubmitBtn.disabled) return;

  const name = accNameInput.value.trim();
  const proxy = accProxyInput.value.trim();

  addSubmitBtn.disabled = true;
  addFormError.hidden = true;

  if (editingAccount) {
    // --- Edit mode ---
    addSubmitBtn.textContent = 'Saving...';

    const body = { id: editingAccount.id };
    if (name !== editingAccount.name) body.name = name;
    body.proxy = proxy;

    // Full desired credential state: keep instances {id}, new/changed ones with fields.
    // A missing instance = a delete (resolved on the server).
    body.platforms = gatherCredentials();

    try {
      await updateAccount(body);
      hideAddModal({ discard: true });
      showToast('Account updated', 'success');
      await loadAccounts();
    } catch (err) {
      console.error('[GWS] Edit error:', err);
      addFormError.textContent = err.message;
      addFormError.hidden = false;
    } finally {
      addSubmitBtn.disabled = false;
      addSubmitBtn.textContent = 'Save Changes';
      validateAddForm();
    }
  } else {
    // --- Add mode ---
    addSubmitBtn.textContent = 'Adding...';
    const platforms = gatherCredentials();

    try {
      const created = await addAccount(name, proxy, platforms);
      hideAddModal({ discard: true });
      showToast('Account added', 'success');
      await loadAccounts();
      // Auto-check credentials in the background — health lights up on the card
      const newId = created?.data?.account?.id || created?.account?.id;
      if (newId) backgroundHealthCheck(newId);
    } catch (err) {
      console.error('[GWS] Add error:', err);
      addFormError.textContent = err.message;
      addFormError.hidden = false;
    } finally {
      addSubmitBtn.disabled = false;
      addSubmitBtn.textContent = 'Add Account';
      validateAddForm();
    }
  }
}


/* --- Edit Account --------------------------------------------- */

/** Open the modal in edit mode with masked credentials */
function handleEdit(acc) {
  // Fresh import-token names — so the live instance label resolves correctly
  // (after renaming a token in Settings without reloading the page).
  fetchTokenLabels().then(() => { if (editingAccount === acc) renderAllInstances(); });
  // Restore the edit draft for the same account (if closed accidentally)
  if (modalDraft && modalDraft.editingAccount && modalDraft.editingAccount.id === acc.id) {
    restoreModalDraft(modalDraft);
    addModal.hidden = false;
    document.body.style.overflow = 'hidden';
    requestAnimationFrame(() => accNameInput.focus());
    showToast('Restored unsaved draft', 'info');
    return;
  }

  resetAddForm();
  editingAccount = acc;

  addModalTitle.textContent = 'Edit Account';
  addSubmitBtn.textContent = 'Save Changes';
  addSubmitBtn.disabled = false;
  credsHint.textContent = 'Leave fields empty to keep current credentials';

  // Fill the main fields
  accNameInput.value = acc.name || '';
  accProxyInput.value = acc.proxy || '';

  // Instance state from saved credentials (masked): empty values = keep
  const masked = acc.masked_credentials || {};
  for (const p of Object.keys(instState)) {
    const list = masked[p] || [];
    if (list.length > 0) {
      const health = acc.health || {};
      instState[p] = list.map((m) => {
        const h = health[m.id];
        return {
          uid: ++instSeq,
          id: m.id,
          label: m.label || '',
          proxy: m.proxy || '',
          proxyOn: !!m.proxy, // override on if the saved instance had its own proxy
          values: {},
          masked: m,
          check: h ? (h.ok ? 'ok' : 'fail') : null, // last known status from the server
        };
      });
    } else {
      instState[p] = [newInstance(p)];
    }
  }
  renderAllInstances();

  // Open the first configured platform
  const firstConfigured = ['csfloat', 'dmarket', 'csmoney', 'buff163'].find((p) => (masked[p] || []).length > 0) || 'csfloat';
  setActivePlatform(firstConfigured);

  updatePanelStatuses();

  addModal.hidden = false;
  document.body.style.overflow = 'hidden';
  requestAnimationFrame(() => {
    accNameInput.focus();
  });
}

/** Extract host:port from a proxy URL */
function extractProxyHost(proxy) {
  if (!proxy) return '';
  try {
    const withoutProtocol = proxy.replace(/^[a-z0-9]+:\/\//i, '');
    const afterAt = withoutProtocol.includes('@')
      ? withoutProtocol.split('@').pop()
      : withoutProtocol;
    return afterAt || proxy;
  } catch {
    return proxy;
  }
}


/* --- API Key Setup -------------------------------------------- */
function showSetup() {
  setupOverlay.hidden = false;
}

function hideSetup() {
  setupOverlay.hidden = true;
}

async function handleSetupSubmit(e) {
  e.preventDefault();
  const loginEl = document.getElementById('setup-login');
  const login = (loginEl ? loginEl.value : '').trim().toLowerCase();
  const key = setupApiKey.value.trim();

  setupError.hidden = true;

  if (!login) {
    showSetupError('Enter a login. If you haven\'t set one, run /setlogin <name> in the bot');
    return;
  }
  if (!key) {
    showSetupError('Enter your API key (received from the bot on /adduser).');
    return;
  }
  if (!/^[a-z0-9_-]{3,32}$/.test(login)) {
    showSetupError('Login must be 3-32 chars: a-z, 0-9, _, -');
    return;
  }
  if (!/^[0-9a-f]{64}$/i.test(key)) {
    showSetupError('API key has the wrong format: 64 hex characters expected.');
    return;
  }

  try {
    await authLogin(login, key);
    hideSetup();
    await loadAccounts();
    await fetchMe();
  } catch (err) {
    let hint = '';
    if (err.message && err.message.toLowerCase().includes('invalid login or api key')) {
      hint = '\n\nChecklist:\n• Check the login case (lowercase)\n• Login set via /setlogin in the bot?\n• Key copied in full (64 characters)?\n• Lost the key? Run /newkey <current> in the bot, or have an admin redo /removeuser + /adduser';
    } else if (err.message && err.message.toLowerCase().includes('too many')) {
      hint = '\n\nToo many failed attempts. Wait a minute.';
    }
    showSetupError((err.message || 'Login failed') + hint);
  }
}

function showSetupError(msg) {
  setupError.textContent = msg;
  setupError.style.whiteSpace = 'pre-line';
  setupError.hidden = false;
}


/* --- Load accounts -------------------------------------------- */
// Map id_hash → current import-token name (for live-resolving the instance name on the card).
let _tokenLabels = {};
async function fetchTokenLabels() {
  try {
    const resp = await fetch('/api/auth/import-tokens', { credentials: 'same-origin' });
    if (!resp.ok) return;
    const json = await resp.json();
    const tokens = (json.data && json.data.tokens) || json.tokens || [];
    const map = {};
    for (const t of tokens) if (t.id_hash) map[t.id_hash] = t.label || '';
    _tokenLabels = map;
  } catch (e) { /* non-critical — fall back to the label snapshot */ }
}

async function loadAccounts() {
  showLoading();
  try {
    await fetchTokenLabels(); // fresh token names before rendering cards
    const list = await fetchAccounts();
    renderAccounts(list);
  } catch (err) {
    console.error('[GWS] Load error:', err);
    hideLoading();
    if (err.message.includes('unauthorized') || err.message.includes('401') || err.message.includes('Unauthorized')) {
      showSetup();
    } else {
      showToast('Failed to load accounts: ' + err.message, 'error');
      renderAccounts([]);
    }
  }
}


/* --- Helpers -------------------------------------------------- */
function formatRelativeTime(isoString) {
  if (!isoString) return 'Never';

  const date = new Date(isoString);
  const now = new Date();
  const diffMs = now - date;
  const diffSec = Math.floor(diffMs / 1000);
  const diffMin = Math.floor(diffSec / 60);
  const diffHr = Math.floor(diffMin / 60);
  const diffDay = Math.floor(diffHr / 24);

  if (diffSec < 60) return 'just now';
  if (diffMin < 60) return diffMin + 'm ago';
  if (diffHr < 24) return diffHr + 'h ago';
  if (diffDay < 30) return diffDay + 'd ago';

  return date.toLocaleDateString('en-US', {
    month: 'short',
    day: 'numeric',
    year: date.getFullYear() !== now.getFullYear() ? 'numeric' : undefined,
  });
}


/* --- Buff163 Extension Integration ----------------------------- */
// Communicates via a CustomEvent bridge (the content script is injected by the extension automatically)

// Listen for responses from the bridge
window.addEventListener('gws-buff-response', (e) => {
  const { requestId, response } = e.detail || {};
  const pending = _buffPending.get(requestId);
  if (pending) {
    _buffPending.delete(requestId);
    pending.resolve(response);
  }
});

// Send a request to the extension via the bridge, return a Promise
function sendBuffRequest(payload) {
  return new Promise((resolve) => {
    if (!buffExtAvailable) {
      resolve({ error: 'extension not available' });
      return;
    }
    const requestId = 'br-' + (++_buffReqCounter);
    _buffPending.set(requestId, { resolve });

    // Timeout in case no response arrives (2 min for fetch-history)
    setTimeout(() => {
      if (_buffPending.has(requestId)) {
        _buffPending.delete(requestId);
        resolve({ error: 'request timeout' });
      }
    }, 120000);

    window.dispatchEvent(new CustomEvent('gws-buff-request', {
      detail: { requestId, payload }
    }));
  });
}

// Auto-detect — bridge.js sets window.__gwsBuffExtReady = true + dispatches an event
function detectBuffExtension() {
  const banner = document.getElementById('buff-ext-banner');
  let detected = false;

  function setAutofillButtons(enabled) {
    document.querySelectorAll('button[data-action="autofill"]').forEach((b) => {
      b.disabled = !enabled;
    });
  }

  function markAvailable() {
    if (detected) return;
    detected = true;
    buffExtAvailable = true;
    if (banner) banner.hidden = true;
    setAutofillButtons(true);
  }

  function markUnavailable() {
    if (detected) return;
    buffExtAvailable = false;
    if (banner) banner.hidden = false;
    setAutofillButtons(false);
  }

  // 1. Listen for the ready event (in case bridge.js loads later)
  window.addEventListener('gws-buff-ext-ready', markAvailable);

  // 2. Check the flag (in case bridge.js loaded before us)
  if (window.__gwsBuffExtReady) {
    markAvailable();
    return;
  }

  // 3. Poll the flag — bridge.js loads on document_idle, may be slightly later
  let attempts = 0;
  const poll = setInterval(() => {
    if (window.__gwsBuffExtReady || detected) {
      markAvailable();
      clearInterval(poll);
      return;
    }
    if (++attempts >= 5) {
      clearInterval(poll);
      markUnavailable();
    }
  }, 1000);
}

// Autofill a Buff163 cookie from the extension — into a specific instance
async function handleBuffAutofill(uid, btn) {
  if (!buffExtAvailable) {
    showToast('Extension not available', 'error');
    return;
  }

  const inst = findInst('buff163', uid);
  if (!inst) return;

  if (btn) { btn.textContent = '...'; btn.disabled = true; }

  const resp = await sendBuffRequest({ type: 'get-cookies' });

  if (btn) { btn.textContent = 'Autofill'; btn.disabled = false; }

  if (!resp || resp.error) {
    showToast('Error: ' + (resp?.error || 'no response'), 'error');
    return;
  }
  if (!resp.cookie) {
    showToast('No cookies found — login to buff.163.com first', 'error');
    return;
  }

  inst.values.cookie = resp.cookie;
  inst.check = null;
  const textarea = document.querySelector('textarea[data-uid="' + uid + '"][data-field="cookie"]');
  if (textarea) textarea.value = resp.cookie;
  validateAddForm();
  updateSideStatuses();
  showToast('Cookie autofilled', 'success');
}

// Sync Buff163 — fetches data via the extension and sends it to the server
async function handleBuffSync(accountId) {
  if (!buffExtAvailable) {
    showToast('Extension not available', 'error');
    return;
  }

  showToast('Getting exchange rate...', 'info');

  const rateResp = await sendBuffRequest({ type: 'get-exchange-rate' });
  if (!rateResp || rateResp.error || !rateResp.rate) {
    showToast('Failed to get exchange rate: ' + (rateResp?.error || 'unknown'), 'error');
    return;
  }

  showToast('Fetching Buff163 history...', 'info');

  const historyResp = await sendBuffRequest({ type: 'fetch-history' });
  if (!historyResp || historyResp.error) {
    showToast('Failed to fetch history: ' + (historyResp?.error || 'unknown'), 'error');
    return;
  }

  showToast('Importing to server...', 'info');

  try {
    const resp = await fetch('/api/import/buff', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      credentials: 'same-origin',
      body: JSON.stringify({
        account_id: accountId,
        exchange_rate: rateResp.rate,
        purchases: historyResp.purchases,
        sales: historyResp.sales,
      }),
    });

    const json = await resp.json();
    if (!resp.ok) {
      throw new Error(json.error || 'Import failed');
    }

    showToast(json.data?.message || 'Buff163 import complete', 'success');
    await loadAccounts();
  } catch (err) {
    showToast('Import error: ' + err.message, 'error');
  }
}


/* --- Event listeners ------------------------------------------ */

// FAB + empty state add button
fabAdd.addEventListener('click', showAddModal);
emptyAddBtn.addEventListener('click', showAddModal);

// Modal close
// Overlay / X / Escape — treated as an accidental close: the draft is kept.
// Cancel — an explicit dismissal: the draft is discarded.
addModalOverlay.addEventListener('click', () => hideAddModal());
addModalClose.addEventListener('click', () => hideAddModal());
addCancelBtn.addEventListener('click', () => hideAddModal({ discard: true }));

// Escape key
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && !addModal.hidden) {
    hideAddModal();
  }
});

// Event delegation inside the form: instance inputs, action buttons, smart paste
addForm.addEventListener('input', (e) => {
  const t = e.target;
  if (!t.dataset?.uid || !t.dataset.platform) return;
  const inst = findInst(t.dataset.platform, t.dataset.uid);
  if (!inst) return;
  if (t.dataset.role === 'label') {
    inst.label = t.value;
  } else if (t.dataset.role === 'proxy') {
    inst.proxy = t.value;
    inst.check = null; // proxy changed — the previous check is stale
  } else if (t.dataset.field) {
    inst.values[t.dataset.field] = t.value;
    inst.check = null; // credentials changed — the previous check is stale
    const resultEl = document.getElementById('check-result-' + inst.uid);
    if (resultEl) resultEl.hidden = true;
  }
});

addForm.addEventListener('paste', handleSmartPaste);

// Proxy override toggle: show/hide the field, and clear the proxy when turned off
addForm.addEventListener('change', (e) => {
  const t = e.target;
  if (t.dataset?.role !== 'proxy-toggle') return;
  const inst = findInst(t.dataset.platform, t.dataset.uid);
  if (!inst) return;
  inst.proxyOn = t.checked;
  const pgroup = addForm.querySelector('[data-proxy-group="' + t.dataset.uid + '"]');
  if (pgroup) pgroup.hidden = !t.checked;
  const pinput = pgroup?.querySelector('input[data-role="proxy"]');
  if (!t.checked) {
    inst.proxy = '';
    if (pinput) pinput.value = '';
  } else if (pinput) {
    pinput.focus();
  }
  validateAddForm();
});

addForm.addEventListener('click', (e) => {
  const btn = e.target.closest('button[data-action], button[data-add]');
  if (!btn) return;

  // + Add credentials. Cookie platforms (live, synced via extension) can't be added manually —
  // cookies aren't entered on the server; instances appear on their own by identity at extension sync.
  if (btn.dataset.add) {
    const p = btn.dataset.add;
    if (p === 'csmoney' || p === 'buff163' || p === 'youpin') return;
    instState[p].push(newInstance(p));
    renderInstances(p);
    updateSideStatuses();
    return;
  }

  const uid = btn.dataset.uid;
  switch (btn.dataset.action) {
    case 'check':
      handleCheckInstance(btn.dataset.platform, uid, btn);
      break;
    case 'remove': {
      const p = btn.dataset.platform;
      instState[p] = instState[p].filter((i) => i.uid !== Number(uid));
      if (instState[p].length === 0) instState[p].push(newInstance(p));
      renderInstances(p);
      validateAddForm();
      updateSideStatuses();
      break;
    }
    case 'autofill':
      handleBuffAutofill(uid, btn);
      break;
    case 'move':
      toggleMoveMenu(btn, btn.dataset.platform, uid);
      break;
  }
});

// Platform sidebar: click — show the platform's form on the right
document.querySelectorAll('#platform-side .acc-side__item').forEach((item) => {
  item.addEventListener('click', () => {
    const p = item.dataset.platform;
    setActivePlatform(p);
    requestAnimationFrame(() => {
      credsPanels[p].querySelector('input, textarea')?.focus({ preventScroll: true });
    });
  });
});

// Update the "filled" markers in the sidebar on input
addForm.addEventListener('input', updateSideStatuses);



// Validate the form on input
addForm.addEventListener('input', validateAddForm);

// Submit
addForm.addEventListener('submit', handleAddSubmit);

// Setup form
setupForm.addEventListener('submit', handleSetupSubmit);


/* --- Init ----------------------------------------------------- */
async function init() {
  // Check the session via /api/auth/me. No session → go to Home (login is there).
  const me = await fetchMe();
  if (!me) {
    window.location.href = '/';
    return;
  }

  loadAccounts();
  detectBuffExtension();
}

window.addEventListener('beforeunload', () => {
  stopProgressPolling();
});

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', init);
} else {
  init();
}
