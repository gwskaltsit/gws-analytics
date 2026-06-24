// GWS Helper — self-contained background (Firefox event page / Chromium SW).
//
// Pulls history from the LIVE browser session (credentials:include) and pushes it to the GWS
// backend under a scoped import token. Cookies NEVER leave for the server. Identity (steam_id +
// nickname) comes FROM THE PLATFORM ITSELF (buff steam/info, csmoney personal-info), not from the
// shared steamcommunity, since a user may have DIFFERENT Steam accounts per platform. The popup
// sends only the platform KEY; domains/URLs are hardcoded here (security gate). Cookies/UA/Referer
// are controlled by the browser — we never set them ourselves.

const MAX_PAGES = 200; // hard cap against runaway pagination (csmoney)
const FETCH_TIMEOUT_MS = 20000;
const LOG_CAP = 80;

// Buff163 enforces aggressive anti-bot — separate, stricter limits.
// page_size=200 (like cyberbebebe/cs2-profit-checker) halves the number of requests for the same
// volume — the main lever against rate-limiting. Pause with jitter (a fixed interval is easier to
// flag). And unlike that reference, we have a cap and an incremental cursor, so repeat syncs are
// short — only the first full walk is slow.
const BUFF_PAGE_SIZE = 200;     // records per page (Buff accepts 200)
const BUFF_MAX_PAGES = 100;     // x200 = up to 20k records/type — plenty for a personal account
const BUFF_PAGE_DELAY = 1500;   // base pause between pages, ms
const BUFF_PAGE_JITTER = 1000;  // + random 0..1000 ms → effectively 1.5–2.5s/page

// YouPin (悠悠有品) — the API requires explicit Authorization(uu_token)+uk(WEB_UK) headers, which
// credentials:include doesn't carry, so we read the token from an open youpin tab (executeScript).
const YOUPIN_API = 'https://api.youpin898.com';
const YOUPIN_GET_USER = '/api/user/Account/getUserInfo';
const YOUPIN_BUY = '/api/youpin/bff/trade/sale/v1/buy/list';
const YOUPIN_SELL = '/api/youpin/bff/trade/sale/v1/sell/list';
const YOUPIN_ORDER_DONE = 340;  // orderStatus for completed orders
const YOUPIN_PAGE_SIZE = 20;
const YOUPIN_MAX_PAGES = 200;   // x20 = up to 4k orders/type
const YOUPIN_PAGE_DELAY = 700;  // base between pages, ms
const YOUPIN_PAGE_JITTER = 600; // + 0..600 ms
const YOUPIN_TAB_GLOBS = ['*://*.youpin898.com/*', '*://youpin898.com/*'];

// Platform registry — the single source of domains. probe() → {ok, name, steamID}; fetch() → payload.
const PLATFORMS = {
  csmoney: { label: 'CS.Money', probe: csmoneyProbe, fetch: csmoneyFetch, importPath: '/api/import/csmoney' },
  buff163: { label: 'Buff163', probe: buffProbe, fetch: buffFetch, importPath: '/api/import/buff' },
  youpin: { label: 'YouPin', probe: youpinProbe, fetch: youpinFetch, importPath: '/api/import/youpin' },
};

function sleep(ms) { return new Promise((r) => setTimeout(r, ms)); }
function jitteredDelay(base, spread) { return base + Math.floor(Math.random() * spread); }

// ---------- resilience: sync mutex + worker keepalive ----------
// Mutex: don't start a second sync of the SAME platform (duplicate work, rate-limit risk).
// Different platforms parallelize freely (different domains).
const _activeSyncs = new Set();

// The Chrome MV3 service worker sleeps when idle; during pauses between pages (setTimeout) it can
// be killed, aborting a long sync. A periodic no-op chrome API call resets the idle timer.
// Ref-counted — several parallel syncs share one timer. Harmless on Firefox.
let _keepAliveTimer = null;
let _keepAliveRefs = 0;
function startKeepAlive() {
  _keepAliveRefs++;
  if (_keepAliveTimer) return;
  _keepAliveTimer = setInterval(() => {
    try { chrome.runtime.getPlatformInfo(() => { void chrome.runtime.lastError; }); } catch { /* noop */ }
  }, 20000);
}
function stopKeepAlive() {
  if (_keepAliveRefs > 0) _keepAliveRefs--;
  if (_keepAliveRefs === 0 && _keepAliveTimer) { clearInterval(_keepAliveTimer); _keepAliveTimer = null; }
}

// fetch with timeout — a hung request won't stall the whole sync.
async function tfetch(url, opts = {}) {
  const ctrl = new AbortController();
  const t = setTimeout(() => ctrl.abort(), FETCH_TIMEOUT_MS);
  try {
    return await fetch(url, Object.assign({ signal: ctrl.signal }, opts));
  } finally {
    clearTimeout(t);
  }
}

// ---------- storage (callback wrapper: chrome.* isn't always promisified in Firefox) ----------
function storageGet(keys) { return new Promise((res) => chrome.storage.local.get(keys, (v) => res(v || {}))); }
function storageSet(obj) { return new Promise((res) => chrome.storage.local.set(obj, () => res())); }

// ---------- persisted log (survives popup close) ----------
function nowHHMMSS() { return new Date().toTimeString().slice(0, 8); }
async function appendLog(msg) {
  const v = await storageGet(['logLines']);
  const arr = Array.isArray(v.logLines) ? v.logLines : [];
  arr.unshift(`${nowHHMMSS()}  ${msg}`);
  if (arr.length > LOG_CAP) arr.length = LOG_CAP;
  await storageSet({ logLines: arr });
  return arr;
}

// ---------- config ----------
const DEFAULT_FIRST_SYNC_DAYS = 60;
async function getConfig() {
  const v = await storageGet(['serverUrl', 'importToken', 'firstSyncDays']);
  return {
    serverUrl: v.serverUrl || '',
    importToken: v.importToken || '',
    firstSyncDays: v.firstSyncDays || {}, // {csmoney: N, buff163: N} — depth of the FIRST sync
  };
}
async function setConfig(cfg) {
  // Partial merge: persist only the fields provided (the popup sends either creds or settings).
  const patch = {};
  if (cfg.serverUrl !== undefined) {
    const raw = (cfg.serverUrl || '').trim();
    if (raw) {
      // http(s) only and no embedded credentials — otherwise a junk origin breaks the gate/bridge.
      let u;
      try { u = new URL(raw); } catch { throw new Error('invalid server URL'); }
      if (u.protocol !== 'http:' && u.protocol !== 'https:') throw new Error('server URL must be http(s)');
      if (u.username || u.password) throw new Error('server URL must not contain credentials');
    }
    patch.serverUrl = raw;
  }
  if (cfg.importToken !== undefined) patch.importToken = (cfg.importToken || '').trim();
  if (cfg.firstSyncDays !== undefined) patch.firstSyncDays = cfg.firstSyncDays;
  await storageSet(patch);
}
// firstSyncDaysFor — depth of a platform's first sync (days), with a default and a ceiling.
function firstSyncDaysFor(cfg, platformKey) {
  const n = Number(cfg.firstSyncDays && cfg.firstSyncDays[platformKey]);
  return Number.isFinite(n) && n > 0 ? Math.min(Math.round(n), 3650) : DEFAULT_FIRST_SYNC_DAYS;
}

// fail — uniform shape for a failed probe: reason + action hint (for the log and the popup).
function fail(reason, hint) {
  return { ok: false, name: '', steamID: '', reason: reason || 'unavailable', hint: hint || '' };
}

// ---------- CS.Money ----------
// Identity: /ru/personal-info/ (HTML with embedded JSON) → "steamId64", "username".
async function csmoneyProbe() {
  try {
    const r = await tfetch('https://cs.money/ru/personal-info/', {
      credentials: 'include',
      headers: { 'x-client-app': 'web' },
    });
    if (!r.ok) {
      // A 403 from cs.money is almost always Cloudflare blocking a request from a risky IP
      // (VPN/proxy), even with a valid cookie: clearance is tied to IP+fingerprint. First thing
      // to try is turning the VPN off.
      const hint = r.status === 403
        ? 'often caused by a VPN/proxy — Cloudflare blocks their IPs. Turn off the VPN/proxy and retry (or open cs.money and pass the check)'
        : 'open cs.money in a tab and retry';
      return fail(`request failed (HTTP ${r.status})`, hint);
    }
    const t = await r.text();
    const sm = t.match(/"steamId64"\s*:\s*"(\d+)"/);
    if (!sm) return fail('not logged in', 'log into cs.money in a browser tab');
    const nm = t.match(/"username"\s*:\s*"([^"]{1,40})"/);
    return { ok: true, name: nm ? nm[1] : '', steamID: sm[1], reason: '', hint: '' };
  } catch {
    return fail('network error', 'check connection / grant cs.money access in about:addons');
  }
}
// sold sales (final), both types sell + instant_sell. offset = lastItem.offset - 1, capped at MAX_PAGES.
// createTime (or updateTime fallback) in ms; 0 if the field is missing → the stop won't fire (degrades to full walk).
function csmoneyItemMs(it) {
  if (!it) return 0;
  const c = Number(it.createTime);
  if (Number.isFinite(c) && c > 0) return c;
  const u = Number(it.updateTime);
  return Number.isFinite(u) && u > 0 ? u : 0;
}
// sink(chunk, fetchedCount) — pushes each page to the server right away (per-page push):
// progress is saved as we go and survives a browser close. The server dedupes by ID.
async function csmoneyFetch(stopBeforeMs, upperMs, _knownIds, sink) { // _knownIds is buff-only; csmoney cursors by time
  let pushedAny = false;
  for (const type of ['sell', 'instant_sell']) {
    let offsetParam = '';
    let pages = 0;
    let stop = false;
    while (pages++ < MAX_PAGES && !stop) {
      const url = `https://cs.money/2.0/market/history?limit=100&noCache=true${offsetParam}&status=sold&type=${type}`;
      const r = await tfetch(url, { credentials: 'include', headers: { 'x-client-app': 'web' } });
      if (!r.ok) throw new Error(`CS.Money history HTTP ${r.status}`);
      const data = await r.json();
      if (!Array.isArray(data) || data.length === 0) break;
      await appendLog(`  csmoney ${type}: page ${pages} (+${data.length})`);
      const batch = [];
      for (const it of data) {
        it.status = 'sold'; // backend NormalizeSales filters by "sold"
        const t = csmoneyItemMs(it);
        if (upperMs > 0 && t > 0 && t > upperMs) continue; // too new (To) — skip, but keep paginating
        batch.push(it);
      }
      if (batch.length) { await sink({ items: batch }, batch.length); pushedAny = true; }
      // Lower bound: if the last item on the page is older than the cursor, this page is fully covered — stop (overlap handled).
      const last = data[data.length - 1];
      const lastMs = csmoneyItemMs(last);
      if (stopBeforeMs > 0 && lastMs > 0 && lastMs < stopBeforeMs) stop = true;
      if (data.length < 100) break;
      if (stop) break;
      if (last && typeof last.offset === 'number') offsetParam = `&offset=${last.offset - 1}`;
      else break;
      await sleep(1200);
    }
  }
  // Nothing new — still record a successful sync (last_sync/health).
  if (!pushedAny) await sink({ items: [] }, 0);
}

// ---------- Buff163 ----------
// Identity: /account/api/steam/info → data.items[0].{steamid, personaname}. items is an array (up to 3 binds).
async function buffProbe() {
  let r;
  try {
    r = await tfetch(`https://buff.163.com/account/api/steam/info?_=${Date.now()}`, {
      credentials: 'include',
      headers: { 'X-Requested-With': 'XMLHttpRequest' },
    });
  } catch {
    return fail('network error', 'check connection / grant buff.163.com access in about:addons');
  }
  if (r.redirected || !r.ok) return fail('not logged in', 'log into buff.163.com in a browser tab');
  let d;
  try { d = await r.json(); } catch { return fail('not logged in', 'log into buff.163.com in a browser tab'); }
  if (d.code !== 'OK') {
    return fail(d.code === 'Login Required' ? 'not logged in' : `buff error: ${d.code}`, 'log into buff.163.com in a browser tab');
  }
  const items = (d.data && d.data.items) || [];
  if (items.length === 0 || !items[0].steamid) return fail('no Steam bound to this Buff account', 'bind Steam on buff.163.com');
  return { ok: true, name: items[0].personaname || '', steamID: items[0].steamid, reason: '', hint: '' };
}
async function buffExchangeRate() {
  try {
    const r = await tfetch('https://open.er-api.com/v6/latest/CNY');
    const d = await r.json();
    return d && d.rates && d.rates.USD ? d.rates.USD : 0;
  } catch {
    return 0;
  }
}
// buff history with state=success is sorted by TRADE time (updated_at) DESC — newest first
// (confirmed by the prod exporter: it stops at the first already-seen ID). updated_at is in unix
// SECONDS → *1000. Same axis the server stores (record.CreatedAt = updated_at).
function buffSettleMs(it) {
  if (!it) return 0;
  const u = Number(it.updated_at);
  return Number.isFinite(u) && u > 0 ? u * 1000 : 0;
}
const BUFF_EMPTY = { code: 'OK', data: { items: [], goods_infos: {} } };
// Pushes EVERY page right away (per-page) via sink. The chunk is {exchange_rate, purchases, sales}
// with only the relevant side non-empty; the server merges/dedupes. Returns the number of pages pushed.
async function buffHistoryPages(orderType, stopBeforeMs, upperMs, knownIds, rate, sink) {
  const known = knownIds instanceof Set ? knownIds : new Set(knownIds || []);
  const isBuy = orderType === 'buy_order';
  const prefix = isBuy ? 'BF-P-' : 'BF-S-'; // how the server builds record.ID
  let page = 1;
  let totalPage = 0;
  let stop = false;
  let hitKnown = false;
  let pushed = 0;
  while (page <= BUFF_MAX_PAGES && !stop) {
    const url = `https://buff.163.com/api/market/${orderType}/history?game=csgo&page_num=${page}&page_size=${BUFF_PAGE_SIZE}&state=success`;
    const r = await tfetch(url, { credentials: 'include', headers: { 'X-Requested-With': 'XMLHttpRequest' } });
    if (!r.ok) throw new Error(`Buff history HTTP ${r.status}`);
    const data = await r.json();
    if (data.code !== 'OK') throw new Error(`Buff API ${data.code}`);
    const items = (data.data && data.data.items) || [];
    const pageGoods = (data.data && data.data.goods_infos) || {};
    await appendLog(`  buff ${orderType}: page ${page}${(data.data && data.data.total_page) ? '/' + data.data.total_page : ''} (+${items.length})`);
    if (page === 1) totalPage = (data.data && data.data.total_page) || 0;

    const batch = [];
    for (const it of items) {
      // Incremental: hit an already-stored ID → everything past it is old, stop (like the prod exporter).
      if (known.size && known.has(prefix + it.id)) { stop = true; hitKnown = true; break; }
      const sMs = buffSettleMs(it);
      if (upperMs > 0 && sMs > 0 && sMs > upperMs) continue; // too new (To) — skip
      batch.push(it);
    }
    if (batch.length) {
      const pageResp = { code: 'OK', data: { items: batch, goods_infos: pageGoods, total_page: totalPage } };
      await sink(isBuy ? { exchange_rate: rate, purchases: pageResp, sales: BUFF_EMPTY }
                       : { exchange_rate: rate, purchases: BUFF_EMPTY, sales: pageResp }, batch.length);
      pushed++;
    }
    if (stop) break;

    // Lower bound by trade time (first sync / no known ids): page is covered, stop.
    const last = items[items.length - 1];
    const lastMs = buffSettleMs(last);
    if (stopBeforeMs > 0 && lastMs > 0 && lastMs < stopBeforeMs) stop = true;
    if (page >= totalPage || items.length === 0) break;
    if (stop) break;
    page++;
    await sleep(jitteredDelay(BUFF_PAGE_DELAY, BUFF_PAGE_JITTER));
  }
  if (hitKnown) await appendLog(`  buff ${orderType}: reached already-synced data — stop (incremental)`);
  else if (page > BUFF_MAX_PAGES && !stop) {
    await appendLog(`  ⚠ buff ${orderType}: ${BUFF_MAX_PAGES}-page limit reached — walk truncated (narrow the window/depth if you need older data)`);
  }
  return pushed;
}
async function buffFetch(stopBeforeMs, upperMs, knownIds, sink) {
  const rate = await buffExchangeRate();
  if (rate <= 0) throw new Error('CNY→USD rate unavailable');
  const a = await buffHistoryPages('buy_order', stopBeforeMs, upperMs, knownIds, rate, sink);
  const b = await buffHistoryPages('sell_order', stopBeforeMs, upperMs, knownIds, rate, sink);
  // Nothing new — still record a successful sync (last_sync/health).
  if (a + b === 0) await sink({ exchange_rate: rate, purchases: BUFF_EMPTY, sales: BUFF_EMPTY }, 0);
}

// ---------- YouPin (悠悠有品) ----------
// Quirk: the api.youpin898.com API authenticates via Authorization(uu_token)+uk(WEB_UK) headers,
// not a session cookie → credentials:include isn't enough. uu_token lives in a cookie, WEB_UK in
// the youpin898.com localStorage; localStorage is readable ONLY from page context → executeScript.
// No open tab is needed: if there isn't one, we open a background youpin898.com tab, read the token
// and close it (like cyberbebebe/cs2-profit-checker). Cookie+localStorage persist after login, so a
// background tab sees them. All that's required is a valid logged-in session (probe reports if not).
function queryTabs(q) {
  return new Promise((res) => {
    try { chrome.tabs.query(q, (t) => { void chrome.runtime.lastError; res(t || []); }); }
    catch { res([]); }
  });
}
function tabsCreate(opts) {
  return new Promise((res, rej) => {
    try { chrome.tabs.create(opts, (t) => { const e = chrome.runtime.lastError; e ? rej(new Error(e.message)) : res(t); }); }
    catch (err) { rej(err); }
  });
}
function tabsGet(id) {
  return new Promise((res) => {
    try { chrome.tabs.get(id, (t) => { void chrome.runtime.lastError; res(t || null); }); }
    catch { res(null); }
  });
}
function tabsRemove(id) {
  return new Promise((res) => {
    try { chrome.tabs.remove(id, () => { void chrome.runtime.lastError; res(); }); }
    catch { res(); }
  });
}
function execInTab(tabId, func) {
  return new Promise((res, rej) => {
    try {
      chrome.scripting.executeScript({ target: { tabId }, func }, (r) => {
        const e = chrome.runtime.lastError;
        if (e) return rej(new Error(e.message));
        res(r && r[0] ? r[0].result : null);
      });
    } catch (err) { rej(err); }
  });
}
// Extracts {uu, uk} from a youpin tab's context. uu_token is a cookie (not HttpOnly), WEB_UK is in localStorage.
function readYoupinTab(tabId) {
  return execInTab(tabId, () => {
    const m = document.cookie.match(/(?:^|;\s*)uu_token=([^;]+)/);
    return { uu: m ? decodeURIComponent(m[1]) : '', uk: localStorage.getItem('WEB_UK') || '' };
  }).catch(() => null);
}
// Waits for a tab's status==='complete' (poll; status is available without the "tabs" permission).
async function waitTabComplete(tabId, timeoutMs) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const t = await tabsGet(tabId);
    if (!t) return false;
    if (t.status === 'complete') return true;
    await sleep(300);
  }
  return false;
}
// Opens a background youpin tab, reads the token, closes it. Used when no tab is open.
async function readViaTempTab() {
  let tab;
  try { tab = await tabsCreate({ url: 'https://youpin898.com/', active: false }); }
  catch { return null; }
  try {
    await waitTabComplete(tab.id, 15000);
    await sleep(1500); // give the SPA time to initialize cookie/localStorage
    let v = await readYoupinTab(tab.id);
    if (!(v && v.uu)) { await sleep(1500); v = await readYoupinTab(tab.id); } // one retry
    return (v && v.uu) ? v : null;
  } finally {
    if (tab && tab.id != null) await tabsRemove(tab.id);
  }
}
// Short-TTL token cache — so probe and fetch within one sync don't open a tab twice.
let _youpinAuthCache = null; // { auth, exp }
const YOUPIN_AUTH_TTL = 90000;
// Returns {uu, uk} for a live youpin session: cache → existing tab → (if allowOpen) temp tab.
// allowOpen=false on Detect — don't flash a background tab for users who don't use youpin.
async function youpinReadAuth(allowOpen) {
  if (_youpinAuthCache && Date.now() < _youpinAuthCache.exp) return _youpinAuthCache.auth;
  let auth = null;
  const tabs = await queryTabs({ url: YOUPIN_TAB_GLOBS });
  for (const tab of tabs) {
    if (!tab || tab.id == null) continue;
    const v = await readYoupinTab(tab.id);
    if (v && v.uu) { auth = v; break; }
  }
  if (!auth && allowOpen) auth = await readViaTempTab(); // no tab — open a background one ourselves
  if (auth && auth.uu) _youpinAuthCache = { auth, exp: Date.now() + YOUPIN_AUTH_TTL };
  return auth;
}
function youpinHeaders(auth) {
  return {
    'Authorization': auth.uu,
    'uk': auth.uk || '',
    'App-Version': '5.26.0',
    'App-Type': '1',
    'platform': 'pc',
    'Content-Type': 'application/json',
  };
}
// youpinStr/youpinRecordTail — MIRROR of the server (internal/platforms/youpin/types.go recordTail).
// Any change to the ID shape must be made on both sides in sync, or stop-on-known breaks.
function youpinStr(v) {
  if (v == null) return '';
  const s = String(v).trim();
  return (s === '' || s === 'null') ? '' : s;
}
function youpinRecordTail(o, p) {
  const base = youpinStr(o.orderDetailNo) || youpinStr(o.orderNo);
  const asset = youpinStr(p && p.assertId);
  return asset ? base + ':' + asset : base;
}
// Trade time in ms: revocableOfferDeadline takes priority over finishOrderTime (like server orderTime).
function youpinOrderMs(o) {
  for (const raw of [o.revocableOfferDeadline, o.finishOrderTime]) {
    const n = Number(youpinStr(raw));
    if (Number.isFinite(n) && n > 0) return n > 1e12 ? n : n * 1000;
  }
  return 0;
}
async function youpinProbe(opts) {
  // allowOpen: on Detect (false) only existing tabs; on Sync (true) we may open a background one.
  const auth = await youpinReadAuth(!!(opts && opts.allowOpen));
  if (!auth) return fail('not logged in', 'log into youpin898.com once (no need to keep a tab open)');
  let r;
  try {
    r = await tfetch(YOUPIN_API + YOUPIN_GET_USER, { headers: youpinHeaders(auth) });
  } catch {
    return fail('network error', 'grant api.youpin898.com access / check connection');
  }
  if (!r.ok) {
    _youpinAuthCache = null; // token may have expired — clear the cache
    return fail(`request failed (HTTP ${r.status})`, 're-login on youpin898.com and retry');
  }
  let d;
  try { d = await r.json(); } catch { return fail('bad response', ''); }
  const data = d && d.Data;
  if (!data) return fail('not logged in', 're-login on youpin898.com');
  const uid = String(data.UserId || '');
  const steam = String(data.SteamId || '');
  const name = String(data.NickName || '');
  if (!uid && !steam) return fail('no youpin identity', 're-login on youpin898.com');
  return { ok: true, name, steamID: /^\d{17}$/.test(steam) ? steam : '', platformUserID: uid, reason: '', hint: '' };
}
// Pages through one type (buy|sell) with orderStatus=340. Concatenates orderList; stops at the first
// known ID (stop-on-known, like buff) and at the lower time bound (first sync). Returns the shape the
// server expects in youpin.HistoryResponse: { data: { orderList: [...] } }.
const YOUPIN_EMPTY = { data: { orderList: [] } };
// Pushes EVERY page right away (per-page) via sink. Returns the number of pages pushed.
async function youpinHistoryPages(kind, auth, stopBeforeMs, upperMs, knownIds, rate, sink) {
  const path = kind === 'buy' ? YOUPIN_BUY : YOUPIN_SELL;
  const isBuy = kind === 'buy';
  const prefix = isBuy ? 'YP-P-' : 'YP-S-';
  const known = knownIds instanceof Set ? knownIds : new Set(knownIds || []);
  let page = 1;
  let stop = false;
  let hitKnown = false;
  let pushed = 0;
  while (page <= YOUPIN_MAX_PAGES && !stop) {
    const r = await tfetch(YOUPIN_API + path, {
      method: 'POST',
      headers: youpinHeaders(auth),
      body: JSON.stringify({ keys: '', orderStatus: YOUPIN_ORDER_DONE, pageIndex: page, pageSize: YOUPIN_PAGE_SIZE }),
    });
    if (!r.ok) throw new Error(`YouPin ${kind} HTTP ${r.status}`);
    const d = await r.json();
    const orders = (d && d.data && d.data.orderList) || [];
    await appendLog(`  youpin ${kind}: page ${page} (+${orders.length})`);
    if (orders.length === 0) break;

    const batch = [];
    for (const o of orders) {
      // A known ID among the order's items → everything past it is already synced, stop (like the prod exporter).
      if (known.size) {
        const prods = o.productDetailList || [];
        if (prods.some((p) => known.has(prefix + youpinRecordTail(o, p)))) { stop = true; hitKnown = true; break; }
      }
      const ms = youpinOrderMs(o);
      if (upperMs > 0 && ms > 0 && ms > upperMs) continue; // too new (To) — skip
      batch.push(o);
    }
    if (batch.length) {
      const pageResp = { data: { orderList: batch } };
      await sink(isBuy ? { exchange_rate: rate, purchases: pageResp, sales: YOUPIN_EMPTY }
                       : { exchange_rate: rate, purchases: YOUPIN_EMPTY, sales: pageResp }, batch.length);
      pushed++;
    }
    if (stop) break;

    // Lower bound by trade time (first sync / no known ids): covered, stop.
    const lastMs = youpinOrderMs(orders[orders.length - 1]);
    if (stopBeforeMs > 0 && lastMs > 0 && lastMs < stopBeforeMs) break;
    if (orders.length < YOUPIN_PAGE_SIZE) break;
    page++;
    await sleep(jitteredDelay(YOUPIN_PAGE_DELAY, YOUPIN_PAGE_JITTER));
  }
  if (hitKnown) await appendLog(`  youpin ${kind}: reached already-synced data — stop (incremental)`);
  else if (page > YOUPIN_MAX_PAGES && !stop) await appendLog(`  ⚠ youpin ${kind}: ${YOUPIN_MAX_PAGES}-page limit — walk truncated`);
  return pushed;
}
async function youpinFetch(stopBeforeMs, upperMs, knownIds, sink) {
  const auth = await youpinReadAuth(true); // sync — a background tab may be opened
  if (!auth) throw new Error('youpin session not found — log into youpin898.com');
  const rate = await buffExchangeRate(); // open.er-api.com CNY→USD — platform-independent rate
  if (rate <= 0) throw new Error('CNY→USD rate unavailable');
  const a = await youpinHistoryPages('buy', auth, stopBeforeMs, upperMs, knownIds, rate, sink);
  const b = await youpinHistoryPages('sell', auth, stopBeforeMs, upperMs, knownIds, rate, sink);
  // Nothing new — still record a successful sync (last_sync/health).
  if (a + b === 0) await sink({ exchange_rate: rate, purchases: YOUPIN_EMPTY, sales: YOUPIN_EMPTY }, 0);
}

// ---------- push to backend ----------
async function pushImport(platformKey, identity, payload) {
  const cfg = await getConfig();
  if (!cfg.serverUrl || !cfg.importToken) throw new Error('configure server URL + import token first');
  const plat = PLATFORMS[platformKey];
  const url = cfg.serverUrl.replace(/\/+$/, '') + plat.importPath;
  const r = await tfetch(url, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Import-Token': cfg.importToken },
    body: JSON.stringify(Object.assign({ identity, first_sync_days: firstSyncDaysFor(cfg, platformKey) }, payload)),
  });
  const txt = await r.text();
  let j;
  try { j = JSON.parse(txt); } catch {}
  if (!r.ok) throw new Error((j && j.error) || `HTTP ${r.status}: ${txt.slice(0, 200)}`);
  return (j && j.data) || j; // WriteJSON wraps in {success, data} — unwrap it
}

// tokenInfo — looks up the stored import token's label from the server (to show in the popup).
async function tokenInfo() {
  const cfg = await getConfig();
  if (!cfg.serverUrl || !cfg.importToken) return { ok: false };
  try {
    const url = cfg.serverUrl.replace(/\/+$/, '') + '/api/import/whoami';
    const r = await tfetch(url, { headers: { 'X-Import-Token': cfg.importToken } });
    if (!r.ok) return { ok: false };
    const j = await r.json();
    const d = (j && j.data) || j;
    return { ok: true, label: (d && d.label) || '' };
  } catch {
    return { ok: false };
  }
}

// fetchPlan — asks the backend for an incremental sync plan. null on any error (→ full walk).
async function fetchPlan(platformKey, identity) {
  try {
    const cfg = await getConfig();
    if (!cfg.serverUrl || !cfg.importToken) return null;
    const url = cfg.serverUrl.replace(/\/+$/, '') + '/api/sync/plan';
    const r = await tfetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Import-Token': cfg.importToken },
      body: JSON.stringify({ platform: platformKey, identity, first_sync_days: firstSyncDaysFor(cfg, platformKey) }),
    });
    if (!r.ok) return null;
    const j = await r.json();
    return (j && j.data) || null;
  } catch {
    return null;
  }
}

// ---------- orchestration ----------
function steamTail(id) { return id ? '…' + String(id).slice(-8) : ''; }

async function doDetect() {
  await appendLog('detect: start');
  const platforms = {};
  for (const key of Object.keys(PLATFORMS)) {
    await appendLog(`detect: ${key} — probing session…`);
    try {
      const p = await PLATFORMS[key].probe({ allowOpen: false }); // Detect doesn't open background tabs
      platforms[key] = p;
      if (p.ok) {
        await appendLog(`detect: ${key} ✓ ${p.name || '(no name)'} ${steamTail(p.steamID || p.platformUserID)}`.trim());
      } else {
        await appendLog(`detect: ${key} ⚪ not logged in`);
      }
    } catch (e) {
      platforms[key] = { ok: false, name: '', steamID: '' };
      await appendLog(`detect: ${key} ✗ error: ${(e && e.message) || e}`);
    }
  }
  const result = { platforms };
  await storageSet({ lastDetect: result });
  await appendLog('detect: done');
  return result;
}

async function doSync(platformKey, expect) {
  const plat = PLATFORMS[platformKey];
  if (!plat) throw new Error('unknown platform');
  // Mutex: don't start a second sync of the SAME platform (duplicate work, rate-limit risk).
  if (_activeSyncs.has(platformKey)) {
    await appendLog(`sync ${platformKey}: already running — skipped`);
    return { message: 'already running' };
  }
  _activeSyncs.add(platformKey);
  startKeepAlive(); // keep the worker alive for the duration of a long sync (Chrome SW)
  try {
    await appendLog(`sync ${platformKey}: start`);
    await appendLog(`sync ${platformKey}: identifying session…`);
    const p = await plat.probe({ allowOpen: true }); // a youpin sync may open a background tab
    if (!p.ok) throw new Error(`${plat.label} session not active (log in)`);
    // Identity anchor: steam_id (csmoney/buff) OR a native platform_user_id (youpin may have no
    // Steam). At least one is required — otherwise the server can't resolve the account.
    const steamID = String(p.steamID || '');
    // platform_user_id from the marketplace response (untrusted) — keep only a safe charset.
    const platformUserID = String(p.platformUserID || '').replace(/[^\w.-]/g, '').slice(0, 64);
    if (!steamID && !platformUserID) throw new Error(`${plat.label}: no identity (steam or user id) from platform`);
    // steam_id comes from the marketplace response (potentially hostile) — validate the format (17 digits).
    if (steamID && !/^\d{17}$/.test(steamID)) {
      throw new Error(`${plat.label}: suspicious Steam ID from the platform — sync cancelled`);
    }
    // A card-triggered sync is bound to an instance: if the instance ALREADY has a known identity
    // (steam_id and/or platform_user_id), the browser MUST be the same account. A mismatch, or an
    // inability to confirm the expected anchor, cancels the sync and tells the user explicitly.
    // (Empty expect = first sync of an unbound instance: we learn the identity, nothing to match.)
    const expSteam = String((expect && expect.steam_id) || '');
    const expUserID = String((expect && expect.platform_user_id) || '');
    if (expSteam && steamID !== expSteam) {
      throw new Error(`${plat.label}: a different account is in the browser (steam ${steamTail(steamID || '—')}, expected ${steamTail(expSteam)}) — sync cancelled`);
    }
    if (expUserID && platformUserID !== expUserID) {
      throw new Error(`${plat.label}: a different account is in the browser (id ${steamTail(platformUserID || '—')}, expected ${steamTail(expUserID)}) — sync cancelled`);
    }
    // Nickname from the marketplace (untrusted) — strip HTML-significant and control chars so it
    // can't become a stored-XSS vector in the site UI (the server must escape on render too).
    const nickname = String(p.name || '').replace(/[<>"'&\x00-\x1f\x7f]/g, '').slice(0, 64);
    await appendLog(`sync ${platformKey}: ${nickname || '(no name)'} ${steamTail(steamID || platformUserID)}`);
    const identity = { steam_id: steamID, platform_user_id: platformUserID, nickname };

    // Plan: incremental sync cursor + SyncConfig. null/unavailable → full walk (safe).
    await appendLog(`sync ${platformKey}: requesting sync plan…`);
    const plan = await fetchPlan(platformKey, identity);
    if (plan && plan.enabled === false) {
      await appendLog(`sync ${platformKey}: ⊘ disabled in sync config — skipped`);
      return { message: 'skipped (disabled)' };
    }
    const stopBeforeMs = (plan && plan.stop_before_ms) || 0; // 0 → full walk
    const upperMs = (plan && plan.upper_ms) || 0;
    const knownIds = (plan && plan.known_ids) || []; // buff/youpin: stop at the first of these
    if (!plan) {
      await appendLog(`sync ${platformKey}: no plan (server old/down) — full walk`);
    } else {
      const since = stopBeforeMs ? ' since ' + new Date(stopBeforeMs).toISOString().slice(0, 10) : '';
      const inc = knownIds.length ? ` (stop-on-known: ${knownIds.length} ids)` : '';
      await appendLog(`sync ${platformKey}: plan = ${plan.full_resync ? 'full window' : 'incremental'}${since}${inc}${plan.exists === false ? ' (new account)' : ''}`);
    }

    // Per-page push: each page goes to the server immediately → progress survives an abort/close.
    const totals = { fetched: 0, purchases: 0, sales: 0, batches: 0, created: false };
    const sink = async (chunk, fetchedCount) => {
      totals.fetched += fetchedCount || 0;
      const res = await pushImport(platformKey, identity, chunk);
      totals.purchases += (res && res.purchases) || 0;
      totals.sales += (res && res.sales) || 0;
      if (res && res.created) totals.created = true;
      totals.batches++;
      return res;
    };

    await appendLog(`sync ${platformKey}: fetching + pushing per page…`);
    await plat.fetch(stopBeforeMs, upperMs, knownIds, sink);

    const added = totals.purchases + totals.sales;
    const msg = `+${added} new (${totals.fetched} fetched, ${totals.batches} batches)`;
    await appendLog(`sync ${platformKey}: ✓ ${msg}${totals.created ? ' (new account)' : ''}`);
    return { message: msg, created: totals.created, purchases: totals.purchases, sales: totals.sales };
  } finally {
    _activeSyncs.delete(platformKey);
    stopKeepAlive();
  }
}

// ---------- site bridge (content script on the GWS server origin) ----------
// Register bridge.js dynamically: the server origin is set in the settings, so a static
// manifest can't cover it. Requires a granted host permission (the popup requests it).
function hasOriginPerm(origin) {
  return new Promise((res) => {
    try { chrome.permissions.contains({ origins: [origin] }, (v) => { void chrome.runtime.lastError; res(!!v); }); }
    catch { res(false); }
  });
}

function unregBridge() {
  return new Promise((res) => {
    try { chrome.scripting.unregisterContentScripts({ ids: ['gws-bridge'] }, () => { void chrome.runtime.lastError; res(); }); }
    catch { res(); }
  });
}

function regBridge(origin) {
  return new Promise((res, rej) => {
    try {
      chrome.scripting.registerContentScripts([{
        id: 'gws-bridge',
        js: ['bridge.js'],
        matches: [origin],
        runAt: 'document_idle',
        persistAcrossSessions: true,
      }], () => {
        const e = chrome.runtime.lastError;
        e ? rej(new Error(e.message)) : res();
      });
    } catch (err) { rej(err); }
  });
}

async function ensureBridge() {
  try {
    const cfg = await getConfig();
    if (!cfg.serverUrl) return;
    // Match patterns do NOT support a port (":9999" → invalid pattern): host only.
    // A pattern without a port matches any port on that host.
    const u = new URL(cfg.serverUrl);
    const origin = u.protocol + '//' + u.hostname + '/*';
    if (!(await hasOriginPerm(origin))) {
      await appendLog(`bridge: no host permission for ${origin} — open the popup and click Detect`);
      return;
    }
    await unregBridge();
    await regBridge(origin);
    await appendLog(`bridge: registered on ${origin}`);
  } catch (e) {
    try { await appendLog(`bridge: register failed — ${(e && e.message) || e}`); } catch {}
  }
}

ensureBridge(); // on every event page / SW start
if (chrome.permissions && chrome.permissions.onAdded) {
  chrome.permissions.onAdded.addListener(() => { ensureBridge(); });
}

// ---------- message router ----------
// senderFromGWS — the message came from bridge.js on the configured server origin
// (defense-in-depth; ordinary web pages can't post to onMessage without externally_connectable anyway).
async function senderFromGWS(sender) {
  try {
    const cfg = await getConfig();
    if (!cfg.serverUrl) return false;
    const want = new URL(cfg.serverUrl).origin;
    const got = sender && (sender.origin || (sender.url ? new URL(sender.url).origin : ''));
    return got === want;
  } catch {
    return false;
  }
}

// senderIsPopup — the message is from the extension's own popup (not a content script/page):
// the popup has sender.id === runtime.id and NO sender.tab (the bridge content script sets sender.tab).
function senderIsPopup(sender) {
  return !!(sender && sender.id === chrome.runtime.id && !sender.tab);
}
// Commands that return secrets (getState→importToken) or mutate state — popup only.
// The bridge only sends 'site-sync' (origin-gated). The gate future-proofs us if the surface grows.
const POPUP_ONLY = new Set(['getState', 'setConfig', 'detect', 'sync', 'clearLog']);

chrome.runtime.onMessage.addListener((req, sender, sendResponse) => {
  (async () => {
    try {
      if (POPUP_ONLY.has(req && req.type) && !senderIsPopup(sender)) {
        sendResponse({ ok: false, error: 'sender not allowed' });
        return;
      }
      switch (req && req.type) {
        case 'ping': sendResponse({ ok: true }); break;
        case 'getState': {
          const cfg = await getConfig();
          const v = await storageGet(['lastDetect', 'logLines']);
          sendResponse({ ok: true, config: cfg, lastDetect: v.lastDetect || null, logLines: v.logLines || [] });
          break;
        }
        case 'setConfig': await setConfig(req.config || {}); await appendLog('config saved'); await ensureBridge(); sendResponse({ ok: true }); break;
        case 'detect': sendResponse({ ok: true, result: await doDetect() }); break;
        case 'tokenInfo': sendResponse(await tokenInfo()); break;
        case 'sync': sendResponse({ ok: true, result: await doSync(req.platform) }); break;
        case 'site-sync': { // card trigger (bridge.js) — with strict instance-identity check
          if (!(await senderFromGWS(sender))) {
            sendResponse({ ok: false, error: 'sender not allowed' });
            break;
          }
          const expect = req.expect || (req.expectSteam ? { steam_id: req.expectSteam } : {});
          const result = await doSync(req.platform, expect);
          sendResponse({ ok: true, message: (result && result.message) || 'ok' });
          break;
        }
        case 'clearLog': await storageSet({ logLines: [] }); sendResponse({ ok: true }); break;
        default: sendResponse({ ok: false, error: 'unknown command' });
      }
    } catch (e) {
      const m = (e && e.message) || String(e);
      try { await appendLog(`error: ${m}`); } catch {}
      sendResponse({ ok: false, error: m });
    }
  })();
  return true; // async sendResponse
});
