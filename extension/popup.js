// GWS Helper popup — thin UI. Privileged work lives in background.js.
// State (config + Detect + log) is persisted in storage and restored on open.
// The log streams in real time via storage.onChanged (the SW writes logLines step by step).

const $ = (id) => document.getElementById(id);
function send(msg) { return new Promise((resolve) => chrome.runtime.sendMessage(msg, resolve)); }

// Fixed marketplace origins (in the manifest's optional_host_permissions).
const MARKET_ORIGINS = [
  '*://*.cs.money/*', '*://buff.163.com/*', '*://*.youpin898.com/*', 'https://api.youpin898.com/*',
  'https://open.er-api.com/*',
];

// Derive your GWS server origin from the entered Server URL (self-hosted, any host) —
// no hardcoded IPs. Covered by http://*/* | https://*/* in the manifest.
function serverOrigin() {
  try {
    const u = new URL(($('serverUrl').value || '').trim());
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return null;
    return u.protocol + '//' + u.host + '/*';
  } catch {
    return null;
  }
}

// Call FIRST in a click handler (needs a user gesture). true if access already exists/was granted.
function ensurePermissions() {
  const origins = MARKET_ORIGINS.slice();
  const so = serverOrigin();
  if (so) origins.push(so);
  return new Promise((resolve) => {
    try {
      chrome.permissions.request({ origins }, (granted) => resolve(!!granted));
    } catch {
      resolve(true);
    }
  });
}

function renderLog(lines) { $('log').textContent = (lines || []).join('\n'); }

function renderPlatforms(result) {
  const pdiv = $('platforms');
  pdiv.innerHTML = '';
  const entries = Object.entries(result.platforms || {});
  const steams = new Set(entries.filter(([, p]) => p && p.steamID).map(([, p]) => p.steamID));

  for (const [key, info] of entries) {
    const ok = info && info.ok;
    const name = (info && info.name) || '';
    const steam = (info && info.steamID) || '';
    const ident = steam || (info && info.platformUserID) || ''; // youpin: no steam → native id
    const reason = (info && info.reason) || '';
    const hint = (info && info.hint) || '';

    const row = document.createElement('div');
    row.className = 'prow';

    const textWrap = document.createElement('div');
    const label = document.createElement('div');
    label.className = 'pname';
    const idTail = ident ? ` …${ident.slice(-6)}` : '';
    label.textContent = ok
      ? `🟢 ${key}${name ? ' · ' + name : ''}${idTail}`
      : `⚪ ${key} · ${reason || 'unavailable'}`;
    textWrap.appendChild(label);
    if (!ok && hint) {
      const h = document.createElement('div');
      h.className = 'phint';
      h.textContent = '↳ ' + hint;
      textWrap.appendChild(h);
    }
    row.appendChild(textWrap);

    const btn = document.createElement('button');
    btn.textContent = 'Sync';
    btn.disabled = !ok || !ident;
    btn.addEventListener('click', () => doSync(key, btn));
    row.appendChild(btn);

    pdiv.appendChild(row);
  }

  const warn = $('steam');
  if (steams.size > 1) {
    warn.textContent = '⚠ different Steam accounts across platforms';
    warn.style.color = '#ff6b6b';
  } else if (steams.size === 1) {
    warn.textContent = 'Steam …' + [...steams][0].slice(-8);
    warn.style.color = '';
  } else {
    warn.textContent = 'Steam: — none detected';
    warn.style.color = '';
  }
}

async function loadState() {
  const r = await send({ type: 'getState' });
  if (!r || !r.ok) return;
  if (r.config) {
    $('serverUrl').value = r.config.serverUrl || '';
    $('importToken').value = r.config.importToken || '';
  }
  if (r.lastDetect) renderPlatforms(r.lastDetect);
  renderLog(r.logLines);
  refreshTokenLabel();
}

// Show the label of the pasted import token — fetched from the server by the token itself.
async function refreshTokenLabel() {
  const el = $('tokenLabel');
  if (!el) return;
  if (!$('importToken').value.trim()) { el.textContent = ''; return; }
  el.textContent = 'Checking token…';
  const r = await send({ type: 'tokenInfo' });
  if (r && r.ok) {
    el.textContent = r.label ? ('✓ ' + r.label) : '✓ token valid (no name — set one in Settings)';
    el.style.color = '#10b981';
  } else {
    el.textContent = '✕ token invalid or server unreachable';
    el.style.color = '#ff6b6b';
  }
}

// Live log streaming: the SW writes logLines step by step — reflect them immediately.
chrome.storage.onChanged.addListener((changes, area) => {
  if (area === 'local' && changes.logLines) renderLog(changes.logLines.newValue);
});

$('saveCfg').addEventListener('click', async () => {
  await ensurePermissions(); // in the click (user gesture): the bridge needs access right after Save
  await send({ type: 'setConfig', config: { serverUrl: $('serverUrl').value.trim(), importToken: $('importToken').value.trim() } });
  await loadState();
  refreshTokenLabel();
});

// Sync depth is set on the site (per-instance in the account card). For the FIRST sync of a new
// account the server uses the default (60 days). There's no separate field in the popup anymore.

$('detectBtn').addEventListener('click', async () => {
  const granted = await ensurePermissions(); // first thing, while the user gesture is still valid
  if (!granted) { renderLog(['permission denied — grant site access to detect']); return; }
  $('detectBtn').disabled = true;
  try {
    const r = await send({ type: 'detect' });
    if (r && r.ok) renderPlatforms(r.result);
    else if (r && r.error) renderLog([`detect error: ${r.error}`]);
  } finally {
    $('detectBtn').disabled = false;
  }
});

async function doSync(key, btn) {
  const granted = await ensurePermissions();
  if (!granted) { renderLog(['permission denied — grant site access to sync']); return; }
  btn.disabled = true;
  try {
    const r = await send({ type: 'sync', platform: key });
    // Logs stream via storage.onChanged; refresh platforms/config afterwards.
    if (r && r.ok) await loadState();
  } finally {
    btn.disabled = false;
  }
}

loadState();
