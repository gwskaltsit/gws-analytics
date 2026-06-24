/* ============================================================
   GWS Hub — SDA (Steam Desktop Authenticator)
   Polling auth codes, circular timer, clipboard, account management
   ============================================================ */

'use strict';

/* --- Constants --------------------------------------------- */
const POLL_INTERVAL = 1000;
const TIMER_RADIUS = 14;
const TIMER_CIRCUMFERENCE = 2 * Math.PI * TIMER_RADIUS;
const TIMER_PERIOD = 30;
const INACTIVITY_TIMEOUT = 120000; // 2 min — hide codes when idle

/* --- DOM Cache --------------------------------------------- */
const dom = {
  list: document.getElementById('sda-list'),
  empty: document.getElementById('sda-empty'),
  status: document.getElementById('sda-status'),
  addBtn: document.getElementById('sda-add-btn'),
  modal: document.getElementById('sda-modal'),
  modalBackdrop: document.getElementById('sda-modal-backdrop'),
  modalClose: document.getElementById('sda-modal-close'),
  modalForm: document.getElementById('sda-modal-form'),
  modalError: document.getElementById('sda-modal-error'),
  modalSubmit: document.getElementById('sda-modal-submit'),
  fileInput: document.getElementById('sda-file-input'),
  fileZone: document.getElementById('sda-file-zone'),
  fileZoneText: document.querySelector('.sda-modal__file-zone-text'),
  passwordInput: document.getElementById('sda-password-input'),
  errorBanner: document.getElementById('error-banner'),
  errorMessage: document.getElementById('error-message'),
};

/* --- Auth (cookie session, see /api/auth/*) ---------------- */
// The cookie is sent automatically. We use credentials: 'same-origin'.
function getApiKey() {
  // Legacy code only — should no longer be used.
  return '';
}

function authHeaders() {
  return {};
}

function authJsonHeaders() {
  return { 'Content-Type': 'application/json' };
}

// fetch wrapper with cookie + redirect to login on 401.
async function authFetch(url, opts) {
  opts = opts || {};
  opts.credentials = 'same-origin';
  const resp = await fetch(url, opts);
  if (resp.status === 401) {
    window.location.href = '/';
    throw new Error('Unauthorized');
  }
  return resp;
}

/* --- State ------------------------------------------------- */
let pollTimer = null;
let accounts = [];
let copiedTimers = {};
let isSubmitting = false;
let inactivityTimer = null;
let codesHidden = false;
let currentUser = null;


/* --- User Info ---------------------------------------------- */
async function fetchMe() {
  try {
    const resp = await fetch('/api/auth/me', { credentials: 'same-origin' });
    if (!resp.ok) return;
    const json = await resp.json();
    if (json.success && json.data) {
      currentUser = json.data;
      const el = document.getElementById('header-user');
      if (el) {
        el.textContent = currentUser.display + ' (' + currentUser.role + ')';
      }
    }
  } catch (e) {
    // Non-critical — we just won't show the name
  }
}

/* --- API --------------------------------------------------- */
async function fetchAccounts() {
  const resp = await fetch('/api/sda/accounts', { headers: authHeaders() });
  if (resp.status === 401) { redirectToSetup(); throw new Error('Unauthorized'); }
  if (!resp.ok) throw new Error('HTTP ' + resp.status);
  const json = await resp.json();
  if (json.success === false) throw new Error(json.error || 'API error');
  return json.data || [];
}

async function addAccount(formData) {
  const resp = await fetch('/api/sda/accounts/add', {
    method: 'POST',
    headers: authHeaders(),
    body: formData,
  });
  if (resp.status === 401) { redirectToSetup(); throw new Error('Unauthorized'); }
  const json = await resp.json();
  if (!resp.ok || json.success === false) {
    throw new Error(json.error || 'Failed to add account');
  }
  return json;
}

async function removeAccount(name) {
  const resp = await fetch('/api/sda/accounts/remove', {
    method: 'POST',
    headers: authJsonHeaders(),
    body: JSON.stringify({ name: name }),
  });
  if (resp.status === 401) { redirectToSetup(); throw new Error('Unauthorized'); }
  const json = await resp.json();
  if (!resp.ok || json.success === false) {
    throw new Error(json.error || 'Failed to remove account');
  }
  return json;
}


/* --- Confirmations API ------------------------------------- */
async function fetchConfirmations(name) {
  const resp = await fetch('/api/sda/confirmations?name=' + encodeURIComponent(name), { headers: authHeaders() });
  if (!resp.ok) throw new Error('HTTP ' + resp.status);
  const json = await resp.json();
  if (json.success === false) throw new Error(json.error || 'API error');
  return json.data || [];
}

async function acceptConfirmation(name, id, nonce) {
  const resp = await fetch('/api/sda/confirmations/accept', {
    method: 'POST',
    headers: authJsonHeaders(),
    body: JSON.stringify({ name: name, id: id, nonce: nonce }),
  });
  const json = await resp.json();
  if (!resp.ok || json.success === false) {
    throw new Error(json.error || 'Failed to accept');
  }
  return json;
}

async function declineConfirmation(name, id, nonce) {
  const resp = await fetch('/api/sda/confirmations/decline', {
    method: 'POST',
    headers: authJsonHeaders(),
    body: JSON.stringify({ name: name, id: id, nonce: nonce }),
  });
  const json = await resp.json();
  if (!resp.ok || json.success === false) {
    throw new Error(json.error || 'Failed to decline');
  }
  return json;
}

async function acceptAllConfirmations(name) {
  const resp = await fetch('/api/sda/confirmations/accept-all', {
    method: 'POST',
    headers: authJsonHeaders(),
    body: JSON.stringify({ name: name }),
  });
  const json = await resp.json();
  if (!resp.ok || json.success === false) {
    throw new Error(json.error || 'Failed to accept all');
  }
  return json;
}

/* --- Trades API -------------------------------------------- */
async function fetchTrades(name) {
  const resp = await fetch('/api/sda/trades?name=' + encodeURIComponent(name), { headers: authHeaders() });
  if (!resp.ok) throw new Error('HTTP ' + resp.status);
  const json = await resp.json();
  if (json.success === false) throw new Error(json.error || 'API error');
  return json.data || [];
}

async function acceptTrade(name, tradeOfferId) {
  const resp = await fetch('/api/sda/trades/accept', {
    method: 'POST',
    headers: authJsonHeaders(),
    body: JSON.stringify({ name: name, trade_offer_id: tradeOfferId }),
  });
  const json = await resp.json();
  if (!resp.ok || json.success === false) {
    throw new Error(json.error || 'Failed to accept trade');
  }
  return json;
}

async function declineTrade(name, tradeOfferId) {
  const resp = await fetch('/api/sda/trades/decline', {
    method: 'POST',
    headers: authJsonHeaders(),
    body: JSON.stringify({ name: name, trade_offer_id: tradeOfferId }),
  });
  const json = await resp.json();
  if (!resp.ok || json.success === false) {
    throw new Error(json.error || 'Failed to decline trade');
  }
  return json;
}


/* --- Timer Color ------------------------------------------- */
function timerColor(seconds) {
  if (seconds > 10) return 'green';
  if (seconds >= 5) return 'amber';
  return 'red';
}


/* --- Session Badge Helpers --------------------------------- */
function sessionBadgeClass(acc) {
  if (acc.session_active) return 'sda-badge--active';
  if (acc.has_session) return 'sda-badge--session';
  return 'sda-badge--no-session';
}

function sessionBadgeText(acc) {
  if (acc.session_active) return 'ACTIVE';
  if (acc.has_session) return 'EXPIRED';
  return 'NO SESS';
}


/* --- Build Account Row ------------------------------------- */
function createAccountEl(acc) {
  const row = document.createElement('div');
  row.className = 'sda-account';
  row.setAttribute('role', 'listitem');
  row.dataset.name = acc.name;

  // Info section
  const info = document.createElement('div');
  info.className = 'sda-account__info';

  const nameEl = document.createElement('a');
  nameEl.className = 'sda-account__name';
  nameEl.textContent = acc.name;
  if (acc.steam_id) {
    nameEl.href = 'https://steamcommunity.com/profiles/' + acc.steam_id;
    nameEl.target = '_blank';
    nameEl.rel = 'noopener';
  }

  const meta = document.createElement('div');
  meta.className = 'sda-account__meta';

  const steamId = document.createElement('span');
  steamId.className = 'sda-account__steam-id';
  steamId.textContent = String(acc.steam_id);

  const badges = document.createElement('div');
  badges.className = 'sda-account__badges';

  const pwBadge = document.createElement('span');
  pwBadge.className = 'sda-badge sda-badge--clickable ' + (acc.has_password ? 'sda-badge--password' : 'sda-badge--no-password');
  pwBadge.textContent = acc.has_password ? 'PWD' : 'NO PWD';
  pwBadge.setAttribute('role', 'button');
  pwBadge.setAttribute('tabindex', '0');
  pwBadge.setAttribute('aria-label', 'Edit password for ' + acc.name);

  const sessBadge = document.createElement('span');
  sessBadge.className = 'sda-badge ' + sessionBadgeClass(acc);
  sessBadge.textContent = sessionBadgeText(acc);

  badges.appendChild(pwBadge);
  badges.appendChild(sessBadge);
  meta.appendChild(steamId);
  meta.appendChild(badges);
  info.appendChild(nameEl);
  info.appendChild(meta);

  // Code + Timer wrap
  const codeWrap = document.createElement('div');
  codeWrap.className = 'sda-account__code-wrap';

  const code = document.createElement('div');
  code.className = 'sda-account__code';
  code.textContent = acc.auth_code || '-----';
  code.setAttribute('tabindex', '0');
  code.setAttribute('role', 'button');
  code.setAttribute('aria-label', 'Copy auth code ' + (acc.auth_code || ''));

  const copiedTip = document.createElement('span');
  copiedTip.className = 'sda-account__copied-tip';
  copiedTip.textContent = 'Copied!';
  code.appendChild(copiedTip);

  // Timer SVG
  const timer = document.createElement('div');
  timer.className = 'sda-timer';

  const remaining = acc.time_remaining != null ? acc.time_remaining : 0;
  const color = timerColor(remaining);
  const offset = TIMER_CIRCUMFERENCE * (1 - remaining / TIMER_PERIOD);

  const svgNS = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(svgNS, 'svg');
  svg.setAttribute('class', 'sda-timer__svg');
  svg.setAttribute('viewBox', '0 0 32 32');

  const track = document.createElementNS(svgNS, 'circle');
  track.setAttribute('class', 'sda-timer__track');
  track.setAttribute('cx', '16');
  track.setAttribute('cy', '16');
  track.setAttribute('r', String(TIMER_RADIUS));

  const progress = document.createElementNS(svgNS, 'circle');
  progress.setAttribute('class', 'sda-timer__progress sda-timer__progress--' + color);
  progress.setAttribute('cx', '16');
  progress.setAttribute('cy', '16');
  progress.setAttribute('r', String(TIMER_RADIUS));
  progress.setAttribute('stroke-dasharray', String(TIMER_CIRCUMFERENCE));
  progress.setAttribute('stroke-dashoffset', String(offset));

  svg.appendChild(track);
  svg.appendChild(progress);
  timer.appendChild(svg);

  const timerText = document.createElement('div');
  timerText.className = 'sda-timer__text';
  timerText.textContent = String(remaining);
  timer.appendChild(timerText);

  codeWrap.appendChild(code);
  codeWrap.appendChild(timer);

  // Action buttons wrapper
  const actions = document.createElement('div');
  actions.className = 'sda-account__actions';

  if (acc.has_session) {
    // Confirmations button
    const confsBtn = document.createElement('button');
    confsBtn.className = 'sda-account__confs-btn';
    confsBtn.textContent = 'Confs';
    confsBtn.setAttribute('aria-label', 'View confirmations for ' + acc.name);
    actions.appendChild(confsBtn);

    // Trades button
    const tradesBtn = document.createElement('button');
    tradesBtn.className = 'sda-account__trades-btn';
    tradesBtn.textContent = 'Trades';
    tradesBtn.setAttribute('aria-label', 'View trades for ' + acc.name);
    actions.appendChild(tradesBtn);
  } else if (acc.has_password) {
    // Login button — auth via password + 2FA
    const loginBtn = document.createElement('button');
    loginBtn.className = 'sda-account__login-btn';
    loginBtn.textContent = 'Login';
    loginBtn.setAttribute('aria-label', 'Login to Steam for ' + acc.name);
    actions.appendChild(loginBtn);
  }

  // Remove button
  const removeBtn = document.createElement('button');
  removeBtn.className = 'sda-account__remove';
  removeBtn.textContent = 'Remove';
  removeBtn.setAttribute('aria-label', 'Remove account ' + acc.name);
  actions.appendChild(removeBtn);

  row.appendChild(info);
  row.appendChild(codeWrap);
  row.appendChild(actions);

  return row;
}


/* --- Update Existing Row ----------------------------------- */
function updateAccountEl(el, acc) {
  // Update auth code
  const codeEl = el.querySelector('.sda-account__code');
  if (codeEl) {
    const currentCode = codeEl.childNodes[0];
    const newCode = acc.auth_code || '-----';
    if (currentCode && currentCode.nodeType === Node.TEXT_NODE) {
      if (currentCode.textContent !== newCode) {
        currentCode.textContent = newCode;
      }
    }
    codeEl.setAttribute('aria-label', 'Copy auth code ' + (acc.auth_code || ''));
  }

  // Update timer
  const remaining = acc.time_remaining != null ? acc.time_remaining : 0;
  const color = timerColor(remaining);
  const offset = TIMER_CIRCUMFERENCE * (1 - remaining / TIMER_PERIOD);

  const progress = el.querySelector('.sda-timer__progress');
  if (progress) {
    // On cycle reset (remaining went up) — drop the transition to avoid a reverse animation
    const prevOffset = parseFloat(progress.getAttribute('stroke-dashoffset')) || 0;
    if (offset < prevOffset) {
      // Normal decrease — smooth animation
      progress.style.transition = '';
    } else {
      // Reset (new 30-sec cycle) — instant
      progress.style.transition = 'none';
    }
    progress.setAttribute('stroke-dashoffset', String(offset));
    progress.setAttribute('class', 'sda-timer__progress sda-timer__progress--' + color);
  }

  const timerText = el.querySelector('.sda-timer__text');
  if (timerText) {
    timerText.textContent = String(remaining);
  }

  // Update badges
  const badges = el.querySelectorAll('.sda-badge');
  if (badges.length >= 2) {
    badges[0].className = 'sda-badge sda-badge--clickable ' + (acc.has_password ? 'sda-badge--password' : 'sda-badge--no-password');
    badges[0].textContent = acc.has_password ? 'PWD' : 'NO PWD';
    badges[1].className = 'sda-badge ' + sessionBadgeClass(acc);
    badges[1].textContent = sessionBadgeText(acc);
  }

  // Update action buttons if session state changed
  const actionsEl = el.querySelector('.sda-account__actions');
  const hasLoginBtn = el.querySelector('.sda-account__login-btn');
  const hasConfsBtn = el.querySelector('.sda-account__confs-btn');

  if (acc.has_session && hasLoginBtn && !hasConfsBtn) {
    // Session appeared — replace Login with Confs + Trades
    if (hasLoginBtn) hasLoginBtn.remove();

    const confsBtn = document.createElement('button');
    confsBtn.className = 'sda-account__confs-btn';
    confsBtn.textContent = 'Confs';
    const tradesBtn = document.createElement('button');
    tradesBtn.className = 'sda-account__trades-btn';
    tradesBtn.textContent = 'Trades';

    const removeBtn = actionsEl.querySelector('.sda-account__remove');
    actionsEl.insertBefore(tradesBtn, removeBtn);
    actionsEl.insertBefore(confsBtn, tradesBtn);
  }
}


/* --- Render ------------------------------------------------ */
function render(data) {
  const list = dom.list;
  const empty = dom.empty;

  // Status counter
  const count = data.length;
  dom.status.textContent = count + (count === 1 ? ' account' : ' accounts');

  // Empty state
  if (count === 0) {
    list.innerHTML = '';
    empty.classList.add('sda__empty--visible');
    accounts = data;
    return;
  }

  empty.classList.remove('sda__empty--visible');

  // Build map of existing rows by name
  const existingRows = {};
  let currentRows = list.querySelectorAll('.sda-account');
  for (let i = 0; i < currentRows.length; i++) {
    existingRows[currentRows[i].dataset.name] = currentRows[i];
  }

  // Track which names are in the new data
  const newNames = new Set();

  // Update or insert rows in order
  for (let idx = 0; idx < data.length; idx++) {
    const acc = data[idx];
    newNames.add(acc.name);

    const existing = existingRows[acc.name];
    if (existing) {
      // Update in place — NO DOM move
      updateAccountEl(existing, acc);

      // Ensure correct position (only move if out of order)
      const currentAtPos = list.children[idx];
      if (currentAtPos !== existing) {
        list.insertBefore(existing, currentAtPos || null);
      }
    } else {
      // Create new row with entrance animation
      const el = createAccountEl(acc);
      el.classList.add('sda-account--entering');
      const refNode = list.children[idx] || null;
      list.insertBefore(el, refNode);
    }
  }

  // Remove rows no longer in data
  currentRows = list.querySelectorAll('.sda-account');
  for (let j = currentRows.length - 1; j >= 0; j--) {
    if (!newNames.has(currentRows[j].dataset.name)) {
      currentRows[j].remove();
    }
  }

  accounts = data;
}


/* --- Clipboard --------------------------------------------- */
function copyToClipboard(text) {
  // Clipboard API (HTTPS/localhost only)
  if (navigator.clipboard && navigator.clipboard.writeText) {
    return navigator.clipboard.writeText(text);
  }
  // Fallback for HTTP
  return new Promise(function (resolve, reject) {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.left = '-9999px';
    document.body.appendChild(ta);
    ta.select();
    try {
      document.execCommand('copy');
      resolve();
    } catch (err) {
      reject(err);
    } finally {
      document.body.removeChild(ta);
    }
  });
}

function handleCodeClick(e) {
  const codeEl = e.target.closest('.sda-account__code');
  if (!codeEl) return;

  const text = codeEl.childNodes[0];
  if (!text || text.nodeType !== Node.TEXT_NODE) return;

  const code = text.textContent.trim();
  if (!code || code === '-----') return;

  copyToClipboard(code).then(function () {
    // Visual feedback
    codeEl.classList.add('sda-account__code--copied');

    // Clear previous timer for this element
    const row = codeEl.closest('.sda-account');
    const name = row ? row.dataset.name : '';
    if (copiedTimers[name]) {
      clearTimeout(copiedTimers[name]);
    }

    copiedTimers[name] = setTimeout(function () {
      codeEl.classList.remove('sda-account__code--copied');
      delete copiedTimers[name];
    }, 1200);
  }).catch(function (err) {
    console.warn('[SDA] Clipboard error:', err);
  });
}

// Keyboard support for code copy
function handleCodeKeydown(e) {
  if (e.key === 'Enter' || e.key === ' ') {
    const codeEl = e.target.closest('.sda-account__code');
    if (codeEl) {
      e.preventDefault();
      codeEl.click();
    }
  }
}


/* --- Remove Account ---------------------------------------- */
function handleRemoveClick(e) {
  const btn = e.target.closest('.sda-account__remove');
  if (!btn) return;

  const row = btn.closest('.sda-account');
  if (!row) return;

  const name = row.dataset.name;
  if (!name) return;

  btn.disabled = true;
  btn.textContent = '...';

  removeAccount(name).then(function () {
    // Row will disappear on next poll
  }).catch(function (err) {
    console.error('[SDA] Remove error:', err);
    showError('Failed to remove: ' + err.message);
    btn.disabled = false;
    btn.textContent = 'Remove';
  });
}


/* --- Confirmations Modal ----------------------------------- */
let confsModalAccount = null;

function handleConfsClick(e) {
  const btn = e.target.closest('.sda-account__confs-btn');
  if (!btn) return;

  const row = btn.closest('.sda-account');
  if (!row) return;

  const name = row.dataset.name;
  if (!name) return;

  openConfsModal(name);
}

function openConfsModal(name) {
  confsModalAccount = name;
  const modal = document.getElementById('confs-modal');
  const title = document.getElementById('confs-modal-title');
  const list = document.getElementById('confs-list');
  const loading = document.getElementById('confs-loading');
  const empty = document.getElementById('confs-empty');
  const acceptAllBtn = document.getElementById('confs-accept-all');

  title.textContent = 'Confirmations — ' + name;
  list.innerHTML = '';
  loading.style.display = 'block';
  empty.style.display = 'none';
  acceptAllBtn.style.display = 'none';
  modal.classList.add('sda-modal--open');

  fetchConfirmations(name).then(function (confs) {
    loading.style.display = 'none';

    if (confs.length === 0) {
      empty.style.display = 'block';
      return;
    }

    acceptAllBtn.style.display = 'inline-flex';

    for (let i = 0; i < confs.length; i++) {
      const card = createConfCard(confs[i], name);
      list.appendChild(card);
    }
  }).catch(function (err) {
    loading.style.display = 'none';
    empty.style.display = 'block';
    empty.textContent = 'Error: ' + err.message;
  });
}

function createConfCard(conf, accountName) {
  const card = document.createElement('div');
  card.className = 'conf-card';
  card.dataset.confId = conf.id;
  card.dataset.nonce = conf.nonce;

  const info = document.createElement('div');
  info.className = 'conf-card__info';

  let headline;
  const headlineText = conf.headline || conf.type_name || 'Confirmation #' + conf.id;
  if (conf.type === 2 && conf.creator_id) {
    headline = document.createElement('a');
    headline.href = 'https://steamcommunity.com/tradeoffer/' + conf.creator_id;
    headline.target = '_blank';
    headline.rel = 'noopener';
  } else {
    headline = document.createElement('div');
  }
  headline.className = 'conf-card__headline';
  headline.textContent = headlineText;

  const summary = document.createElement('div');
  summary.className = 'conf-card__summary';
  summary.textContent = conf.summary || '';

  const typeBadge = document.createElement('span');
  typeBadge.className = 'conf-card__type';
  typeBadge.textContent = conf.type_name || 'Type ' + conf.type;

  info.appendChild(headline);
  if (conf.summary) info.appendChild(summary);
  info.appendChild(typeBadge);

  const actions = document.createElement('div');
  actions.className = 'conf-card__actions';

  const acceptBtn = document.createElement('button');
  acceptBtn.className = 'conf-card__accept';
  acceptBtn.textContent = 'Accept';
  acceptBtn.onclick = function () {
    acceptBtn.disabled = true;
    acceptBtn.textContent = '...';
    acceptConfirmation(accountName, conf.id, conf.nonce).then(function () {
      card.remove();
      // Check if empty
      const remaining = document.querySelectorAll('#confs-list .conf-card');
      if (remaining.length === 0) {
        document.getElementById('confs-empty').style.display = 'block';
        document.getElementById('confs-accept-all').style.display = 'none';
      }
    }).catch(function (err) {
      showError('Accept failed: ' + err.message);
      acceptBtn.disabled = false;
      acceptBtn.textContent = 'Accept';
    });
  };

  const declineBtn = document.createElement('button');
  declineBtn.className = 'conf-card__decline';
  declineBtn.textContent = 'Decline';
  declineBtn.onclick = function () {
    declineBtn.disabled = true;
    declineBtn.textContent = '...';
    declineConfirmation(accountName, conf.id, conf.nonce).then(function () {
      card.remove();
      const remaining = document.querySelectorAll('#confs-list .conf-card');
      if (remaining.length === 0) {
        document.getElementById('confs-empty').style.display = 'block';
        document.getElementById('confs-accept-all').style.display = 'none';
      }
    }).catch(function (err) {
      showError('Decline failed: ' + err.message);
      declineBtn.disabled = false;
      declineBtn.textContent = 'Decline';
    });
  };

  actions.appendChild(acceptBtn);
  actions.appendChild(declineBtn);
  card.appendChild(info);
  card.appendChild(actions);

  return card;
}

function handleAcceptAll() {
  const btn = document.getElementById('confs-accept-all');
  if (!confsModalAccount) return;
  btn.disabled = true;
  btn.textContent = 'Accepting...';

  acceptAllConfirmations(confsModalAccount).then(function (res) {
    document.getElementById('confs-list').innerHTML = '';
    document.getElementById('confs-empty').style.display = 'block';
    document.getElementById('confs-empty').textContent = 'No pending confirmations';
    btn.style.display = 'none';
  }).catch(function (err) {
    showError('Accept all failed: ' + err.message);
  }).finally(function () {
    btn.disabled = false;
    btn.textContent = 'Accept All';
  });
}

function closeConfsModal() {
  document.getElementById('confs-modal').classList.remove('sda-modal--open');
  confsModalAccount = null;
}


/* --- Trades Modal ------------------------------------------ */
let tradesModalAccount = null;

function handleTradesClick(e) {
  const btn = e.target.closest('.sda-account__trades-btn');
  if (!btn) return;

  const row = btn.closest('.sda-account');
  if (!row) return;

  const name = row.dataset.name;
  if (!name) return;

  openTradesModal(name);
}

function openTradesModal(name) {
  tradesModalAccount = name;
  const modal = document.getElementById('trades-modal');
  const title = document.getElementById('trades-modal-title');
  const list = document.getElementById('trades-list');
  const loading = document.getElementById('trades-loading');
  const empty = document.getElementById('trades-empty');

  title.textContent = 'Trade Offers — ' + name;
  list.innerHTML = '';
  loading.style.display = 'block';
  empty.style.display = 'none';
  modal.classList.add('sda-modal--open');

  fetchTrades(name).then(function (trades) {
    loading.style.display = 'none';

    if (trades.length === 0) {
      empty.style.display = 'block';
      return;
    }

    for (let i = 0; i < trades.length; i++) {
      const card = createTradeCard(trades[i], name);
      list.appendChild(card);
    }
  }).catch(function (err) {
    loading.style.display = 'none';
    empty.style.display = 'block';
    empty.textContent = 'Error: ' + err.message;
  });
}

function createTradeCard(trade, accountName) {
  const card = document.createElement('div');
  card.className = 'trade-card';

  // Partner info
  const partner = document.createElement('div');
  partner.className = 'trade-card__partner';

  if (trade.partner_avatar) {
    const avatar = document.createElement('img');
    avatar.className = 'trade-card__avatar';
    avatar.src = trade.partner_avatar;
    avatar.alt = '';
    avatar.width = 32;
    avatar.height = 32;
    partner.appendChild(avatar);
  }

  const partnerName = document.createElement('span');
  partnerName.className = 'trade-card__partner-name';
  partnerName.textContent = trade.partner_name || 'Partner #' + trade.partner_id;
  partner.appendChild(partnerName);

  if (trade.message) {
    const msg = document.createElement('span');
    msg.className = 'trade-card__message';
    msg.textContent = '"' + trade.message + '"';
    partner.appendChild(msg);
  }

  // Items sections
  const items = document.createElement('div');
  items.className = 'trade-card__items';

  // Items to give
  const giveSection = document.createElement('div');
  giveSection.className = 'trade-card__section trade-card__section--give';
  const giveLabel = document.createElement('div');
  giveLabel.className = 'trade-card__section-label';
  giveLabel.textContent = 'You give (' + (trade.items_to_give ? trade.items_to_give.length : 0) + ')';
  giveSection.appendChild(giveLabel);

  if (trade.items_to_give) {
    const giveGrid = document.createElement('div');
    giveGrid.className = 'trade-card__item-grid';
    for (let i = 0; i < trade.items_to_give.length; i++) {
      giveGrid.appendChild(createTradeItemEl(trade.items_to_give[i]));
    }
    giveSection.appendChild(giveGrid);
  }

  // Items to receive
  const recvSection = document.createElement('div');
  recvSection.className = 'trade-card__section trade-card__section--receive';
  const recvLabel = document.createElement('div');
  recvLabel.className = 'trade-card__section-label';
  recvLabel.textContent = 'You receive (' + (trade.items_to_receive ? trade.items_to_receive.length : 0) + ')';
  recvSection.appendChild(recvLabel);

  if (trade.items_to_receive) {
    const recvGrid = document.createElement('div');
    recvGrid.className = 'trade-card__item-grid';
    for (let j = 0; j < trade.items_to_receive.length; j++) {
      recvGrid.appendChild(createTradeItemEl(trade.items_to_receive[j]));
    }
    recvSection.appendChild(recvGrid);
  }

  items.appendChild(giveSection);
  items.appendChild(recvSection);

  // Actions
  const actions = document.createElement('div');
  actions.className = 'trade-card__actions';

  const acceptBtn = document.createElement('button');
  acceptBtn.className = 'trade-card__accept';
  acceptBtn.textContent = 'Accept';
  acceptBtn.onclick = function () {
    acceptBtn.disabled = true;
    acceptBtn.textContent = '...';
    acceptTrade(accountName, trade.tradeofferid).then(function () {
      card.remove();
      if (document.querySelectorAll('#trades-list .trade-card').length === 0) {
        document.getElementById('trades-empty').style.display = 'block';
      }
    }).catch(function (err) {
      showError('Accept trade failed: ' + err.message);
      acceptBtn.disabled = false;
      acceptBtn.textContent = 'Accept';
    });
  };

  const declineBtn = document.createElement('button');
  declineBtn.className = 'trade-card__decline';
  declineBtn.textContent = 'Decline';
  declineBtn.onclick = function () {
    declineBtn.disabled = true;
    declineBtn.textContent = '...';
    declineTrade(accountName, trade.tradeofferid).then(function () {
      card.remove();
      if (document.querySelectorAll('#trades-list .trade-card').length === 0) {
        document.getElementById('trades-empty').style.display = 'block';
      }
    }).catch(function (err) {
      showError('Decline trade failed: ' + err.message);
      declineBtn.disabled = false;
      declineBtn.textContent = 'Decline';
    });
  };

  actions.appendChild(acceptBtn);
  actions.appendChild(declineBtn);

  card.appendChild(partner);
  card.appendChild(items);
  card.appendChild(actions);

  return card;
}

function createTradeItemEl(item) {
  const el = document.createElement('div');
  el.className = 'trade-item';

  if (item.icon_url) {
    const img = document.createElement('img');
    img.className = 'trade-item__icon';
    img.src = 'https://community.cloudflare.steamstatic.com/economy/image/' + item.icon_url + '/96fx96f';
    img.alt = item.name || item.market_name || '';
    img.width = 48;
    img.height = 48;
    img.loading = 'lazy';
    el.appendChild(img);
  }

  const name = document.createElement('span');
  name.className = 'trade-item__name';
  name.textContent = item.market_name || item.name || 'Unknown';
  el.appendChild(name);

  return el;
}

function closeTradesModal() {
  document.getElementById('trades-modal').classList.remove('sda-modal--open');
  tradesModalAccount = null;
}


/* --- Password Modal ---------------------------------------- */
let pwdModalAccount = null;

function handlePwdBadgeClick(e) {
  const badge = e.target.closest('.sda-badge--clickable');
  if (!badge) return;
  // Only PWD badges (first badge in the pair)
  const badges = badge.parentElement;
  if (!badges || badge !== badges.children[0]) return;

  const row = badge.closest('.sda-account');
  if (!row) return;

  openPwdModal(row.dataset.name);
}

function openPwdModal(name) {
  pwdModalAccount = name;
  const modal = document.getElementById('pwd-modal');
  const title = document.getElementById('pwd-modal-title');
  const input = document.getElementById('pwd-modal-input');
  const error = document.getElementById('pwd-modal-error');

  title.textContent = 'Password — ' + name;
  input.value = '';
  error.textContent = '';
  modal.classList.add('sda-modal--open');
  setTimeout(function () { input.focus(); }, 100);
}

function closePwdModal() {
  document.getElementById('pwd-modal').classList.remove('sda-modal--open');
  pwdModalAccount = null;
}

function handlePwdSubmit(e) {
  e.preventDefault();
  if (!pwdModalAccount) return;

  const input = document.getElementById('pwd-modal-input');
  const error = document.getElementById('pwd-modal-error');
  const submit = document.getElementById('pwd-modal-submit');
  const password = input.value.trim();

  if (!password) {
    error.textContent = 'Password cannot be empty';
    return;
  }

  submit.disabled = true;
  submit.textContent = 'Saving...';
  error.textContent = '';

  const name = pwdModalAccount;

  // 1. Save the password
  fetch('/api/sda/accounts/update-password', {
    method: 'POST',
    headers: authJsonHeaders(),
    body: JSON.stringify({ name: name, password: password }),
  }).then(function (resp) {
    return resp.json();
  }).then(function (json) {
    if (json.success === false) throw new Error(json.error || 'Failed to save');

    // 2. Auto-login
    submit.textContent = 'Logging in...';
    return fetch('/api/sda/accounts/login', {
      method: 'POST',
      headers: authJsonHeaders(),
      body: JSON.stringify({ name: name }),
    });
  }).then(function (resp) {
    return resp.json();
  }).then(function (json) {
    if (json.success === false) throw new Error(json.error || 'Login failed');
    closePwdModal();
    // Session will update on next poll
  }).catch(function (err) {
    error.textContent = err.message;
  }).finally(function () {
    submit.disabled = false;
    submit.textContent = 'Save & Login';
  });
}


/* --- Login ------------------------------------------------- */
function handleLoginClick(e) {
  const btn = e.target.closest('.sda-account__login-btn');
  if (!btn) return;

  const row = btn.closest('.sda-account');
  if (!row) return;

  const name = row.dataset.name;
  if (!name) return;

  btn.disabled = true;
  btn.textContent = 'Logging in...';

  fetch('/api/sda/accounts/login', {
    method: 'POST',
    headers: authJsonHeaders(),
    body: JSON.stringify({ name: name }),
  }).then(function (resp) {
    return resp.json();
  }).then(function (json) {
    if (json.success === false) throw new Error(json.error || 'Login failed');
    btn.textContent = 'OK!';
    btn.className = 'sda-account__login-btn sda-account__login-btn--ok';
    // Buttons will update on next poll (has_session → true → Confs/Trades appear)
  }).catch(function (err) {
    showError('Login failed: ' + err.message);
    btn.disabled = false;
    btn.textContent = 'Login';
  });
}


/* --- Add Account Modal ------------------------------------- */
function openModal() {
  dom.modal.classList.add('sda-modal--open');
  dom.modalError.textContent = '';
  dom.modalForm.reset();
  dom.fileZone.classList.remove('sda-modal__file-zone--active');
  if (dom.fileZoneText) {
    dom.fileZoneText.textContent = 'Choose file or drag here';
  }
  // Focus first input
  setTimeout(function () {
    dom.fileZone.focus();
  }, 100);
}

function closeModal() {
  dom.modal.classList.remove('sda-modal--open');
}

function handleModalSubmit(e) {
  e.preventDefault();
  if (isSubmitting) return;

  const file = dom.fileInput.files[0];
  if (!file) {
    dom.modalError.textContent = 'Please select a .maFile';
    return;
  }

  isSubmitting = true;
  dom.modalSubmit.disabled = true;
  dom.modalSubmit.textContent = 'Uploading...';
  dom.modalError.textContent = '';

  const fd = new FormData();
  fd.append('mafile', file);

  const pw = dom.passwordInput.value.trim();
  if (pw) {
    fd.append('password', pw);
  }

  addAccount(fd).then(function () {
    closeModal();
    // Will appear on next poll
  }).catch(function (err) {
    dom.modalError.textContent = err.message;
  }).finally(function () {
    isSubmitting = false;
    dom.modalSubmit.disabled = false;
    dom.modalSubmit.textContent = 'Upload';
  });
}

// File zone interactions
function handleFileChange() {
  const file = dom.fileInput.files[0];
  if (file && dom.fileZoneText) {
    dom.fileZoneText.textContent = file.name;
    dom.fileZone.classList.add('sda-modal__file-zone--active');
  }
}

function handleFileZoneClick() {
  dom.fileInput.click();
}

// Drag and drop
function handleDragOver(e) {
  e.preventDefault();
  dom.fileZone.classList.add('sda-modal__file-zone--active');
}

function handleDragLeave() {
  if (!dom.fileInput.files.length) {
    dom.fileZone.classList.remove('sda-modal__file-zone--active');
  }
}

function handleDrop(e) {
  e.preventDefault();
  const files = e.dataTransfer.files;
  if (files.length > 0) {
    dom.fileInput.files = files;
    handleFileChange();
  }
}


/* --- Error Banner ------------------------------------------ */
let errorTimeout = null;

function showError(msg) {
  if (!dom.errorBanner || !dom.errorMessage) return;
  dom.errorMessage.textContent = msg;
  dom.errorBanner.classList.add('error-banner--visible');
  if (errorTimeout) clearTimeout(errorTimeout);
  errorTimeout = setTimeout(function () {
    dom.errorBanner.classList.remove('error-banner--visible');
  }, 5000);
}


/* --- Polling Loop ------------------------------------------ */
let consecutiveErrors = 0;

async function poll() {
  try {
    const data = await fetchAccounts();
    render(data);
    consecutiveErrors = 0;
  } catch (err) {
    consecutiveErrors++;
    if (consecutiveErrors >= 3) {
      showError('Connection lost — retrying...');
    }
    console.warn('[SDA] Poll error:', err.message);
  }
}

function startPolling() {
  fetchMe();
  poll();
  pollTimer = setInterval(poll, POLL_INTERVAL);
}

function stopPolling() {
  if (pollTimer) {
    clearInterval(pollTimer);
    pollTimer = null;
  }
}


/* --- Event Listeners --------------------------------------- */

// Delegated click on account list
dom.list.addEventListener('click', function (e) {
  handleCodeClick(e);
  handleRemoveClick(e);
  handleConfsClick(e);
  handleTradesClick(e);
  handleLoginClick(e);
  handlePwdBadgeClick(e);
});

// Keyboard support
dom.list.addEventListener('keydown', handleCodeKeydown);

// Modal open/close
dom.addBtn.addEventListener('click', openModal);
dom.modalClose.addEventListener('click', closeModal);
dom.modalBackdrop.addEventListener('click', closeModal);

// Escape key closes modals
document.addEventListener('keydown', function (e) {
  if (e.key === 'Escape') {
    if (dom.modal.classList.contains('sda-modal--open')) closeModal();
    if (document.getElementById('pwd-modal').classList.contains('sda-modal--open')) closePwdModal();
    if (document.getElementById('confs-modal').classList.contains('sda-modal--open')) closeConfsModal();
    if (document.getElementById('trades-modal').classList.contains('sda-modal--open')) closeTradesModal();
  }
});

// Password modal
document.getElementById('pwd-modal-close').addEventListener('click', closePwdModal);
document.getElementById('pwd-modal-backdrop').addEventListener('click', closePwdModal);
document.getElementById('pwd-modal-form').addEventListener('submit', handlePwdSubmit);

// Confirmations modal
document.getElementById('confs-modal-close').addEventListener('click', closeConfsModal);
document.getElementById('confs-modal-backdrop').addEventListener('click', closeConfsModal);
document.getElementById('confs-accept-all').addEventListener('click', handleAcceptAll);

// Trades modal
document.getElementById('trades-modal-close').addEventListener('click', closeTradesModal);
document.getElementById('trades-modal-backdrop').addEventListener('click', closeTradesModal);

// Form submit
dom.modalForm.addEventListener('submit', handleModalSubmit);

// File input
dom.fileInput.addEventListener('change', handleFileChange);
dom.fileZone.addEventListener('click', handleFileZoneClick);
dom.fileZone.addEventListener('dragover', handleDragOver);
dom.fileZone.addEventListener('dragleave', handleDragLeave);
dom.fileZone.addEventListener('drop', handleDrop);

// Cleanup on unload
window.addEventListener('beforeunload', function () {
  stopPolling();
  for (const key in copiedTimers) {
    clearTimeout(copiedTimers[key]);
  }
  if (errorTimeout) clearTimeout(errorTimeout);
});


/* --- Auth redirect (API key is entered globally on Accounts) - */
function redirectToSetup() {
  stopPolling();
  window.location.href = '/';
}


/* --- Inactivity Auto-Hide Codes ---------------------------- */
function resetInactivityTimer() {
  if (codesHidden) {
    codesHidden = false;
    document.body.classList.remove('sda-codes-hidden');
  }
  if (inactivityTimer) clearTimeout(inactivityTimer);
  inactivityTimer = setTimeout(function () {
    codesHidden = true;
    document.body.classList.add('sda-codes-hidden');
  }, INACTIVITY_TIMEOUT);
}

document.addEventListener('mousemove', resetInactivityTimer);
document.addEventListener('keydown', resetInactivityTimer);
document.addEventListener('touchstart', resetInactivityTimer);
document.addEventListener('click', resetInactivityTimer);


/* --- Logout ------------------------------------------------ */
function logout() {
  // Logout — server-side session invalidate + clear cookie.
  try { await fetch('/api/auth/logout', { method: 'POST', credentials: 'same-origin' }); } catch (e) {}
  stopPolling();
  accounts = [];
  if (dom.list) dom.list.innerHTML = '';
  if (dom.empty) dom.empty.style.display = '';
  if (dom.status) dom.status.textContent = '-- accounts';
  window.location.href = '/';
}

(function () {
  const btn = document.getElementById('sda-logout-btn');
  if (btn) btn.addEventListener('click', logout);
})();


/* --- Init -------------------------------------------------- */
resetInactivityTimer();
// Cookie session: check /api/auth/me. No session → redirect to login (index.html).
(async () => {
  try {
    const resp = await fetch('/api/auth/me', { credentials: 'same-origin' });
    if (resp.status === 401) {
      redirectToSetup();
      return;
    }
    if (resp.ok) {
      startPolling();
    }
  } catch (e) {
    redirectToSetup();
  }
})();
