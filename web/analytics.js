/* ============================================================
   GWS Hub — Analytics Dashboard
   Live data from unified analytics engine (/api/analytics/*)
   ============================================================ */

'use strict';

/* --- Formatters -------------------------------------------- */
function fmtMoney(cents) {
  const val = Math.abs(cents) / 100;
  const sign = cents < 0 ? '-' : '';
  return sign + '$' + val.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
}

function fmtChange(pct) {
  const sign = pct >= 0 ? '+' : '';
  return sign + pct.toFixed(1) + '%';
}

function fmtPct(val) {
  return val.toFixed(1) + '%';
}


/* --- User info (cookie session based) ---------------------- */
async function fetchMe() {
  try {
    const resp = await fetch('/api/auth/me', { credentials: 'same-origin' });
    if (resp.status === 401) {
      window.location.href = '/'; // no session → go to login
      return;
    }
    if (!resp.ok) return;
    const json = await resp.json();
    if (json.success && json.data) {
      const el = document.getElementById('header-user');
      if (el) el.textContent = json.data.display + ' (' + json.data.role + ')';
    }
  } catch (e) { /* non-critical */ }
}


/* --- API Fetch (cookie session — credentials: same-origin) --- */
async function fetchJSON(url) {
  const resp = await fetch(url, { credentials: 'same-origin' });
  if (resp.status === 401) {
    window.location.href = '/';
    throw new Error('Unauthorized');
  }
  if (!resp.ok) throw new Error('HTTP ' + resp.status);
  const json = await resp.json();
  if (json.success === false) throw new Error(json.error || 'API error');
  return json.data !== undefined ? json.data : json;
}

function analyticsURL(path, params) {
  let url = '/api/analytics/' + path;
  if (params) {
    const qs = new URLSearchParams(params).toString();
    if (qs) url += '?' + qs;
  }
  return url;
}

/* --- Data Freshness ---------------------------------------- */
const FRESHNESS_SOURCES = [
  { id: 'csfloat', label: 'CSFloat',  color: '#42a5f5' },
  { id: 'dmarket', label: 'DMarket',  color: '#00e676' },
  { id: 'csmoney', label: 'CS.Money', color: '#f06292', salesOnly: true },
  { id: 'buff163', label: 'Buff163',  color: '#f4a460' },
  { id: 'youpin',  label: 'YouPin898',   color: '#ffd54f' },
];

function timeAgo(isoString) {
  if (!isoString) return 'no data';
  const diff = Date.now() - new Date(isoString).getTime();
  if (diff < 0) return 'just now';
  const mins = Math.floor(diff / 60000);
  if (mins < 1) return 'just now';
  if (mins < 60) return mins + 'm ago';
  const hrs = Math.floor(mins / 60);
  if (hrs < 24) return hrs + 'h ago';
  const days = Math.floor(hrs / 24);
  if (days < 30) return days + 'd ago';
  const months = Math.floor(days / 30);
  return months + 'mo ago';
}

function freshnessStatus(isoString) {
  if (!isoString) return 'red';
  const diff = Date.now() - new Date(isoString).getTime();
  const hours = diff / 3600000;
  if (hours < 1) return 'green';
  if (hours < 24) return 'amber';
  if (hours < 168) return 'orange';
  return 'red';
}

async function fetchDataFreshness() {
  try {
    return await fetchJSON('/api/analytics/data-freshness');
  } catch (e) {
    console.warn('[Analytics] Data freshness error:', e.message);
    return null;
  }
}

// Collapse the Data Freshness panel (state in localStorage).
function initFreshnessToggle() {
  const panel = document.getElementById('freshness-panel');
  const btn = document.getElementById('freshness-toggle');
  if (!panel || !btn) return;
  const KEY = 'gws_freshness_collapsed';
  function apply(collapsed) {
    panel.classList.toggle('freshness-panel--collapsed', collapsed);
    btn.textContent = collapsed ? '»' : '«';
    btn.title = collapsed ? 'Expand' : 'Collapse';
    btn.setAttribute('aria-expanded', String(!collapsed));
  }
  apply(localStorage.getItem(KEY) === '1');
  btn.addEventListener('click', function () {
    const collapsed = !panel.classList.contains('freshness-panel--collapsed');
    localStorage.setItem(KEY, collapsed ? '1' : '0');
    apply(collapsed);
  });
}

function renderFreshnessPanel(data) {
  const body = document.getElementById('freshness-panel-body');
  if (!body) return;

  if (!data) {
    body.innerHTML = '<div class="freshness-panel__loading">Unavailable</div>';
    return;
  }

  let html = '';
  for (const src of FRESHNESS_SOURCES) {
    const info = data[src.id] || {};
    const buyStatus = src.salesOnly ? null : freshnessStatus(info.latest_purchase);
    const sellStatus = freshnessStatus(info.latest_sale);
    const statuses = src.salesOnly ? [sellStatus] : [buyStatus, sellStatus];
    const worstStatus = statuses.sort((a, b) => {
      const order = { green: 0, amber: 1, orange: 2, red: 3 };
      return (order[b] || 3) - (order[a] || 3);
    })[0];

    html += '<div class="freshness-panel__bot">'
      + '<div class="freshness-panel__bot-header">'
      + '<span class="freshness-panel__dot freshness-panel__dot--' + worstStatus + '" style="--bot-color:' + src.color + '"></span>'
      + '<span class="freshness-panel__bot-name">' + src.label + '</span>'
      + '</div>'
      + '<div class="freshness-panel__rows">';

    if (!src.salesOnly) {
      html += '<div class="freshness-panel__row">'
        + '<span class="freshness-panel__row-label">Buy</span>'
        + '<span class="freshness-panel__row-time freshness-panel__row-time--' + buyStatus + '">'
        + timeAgo(info.latest_purchase)
        + '</span>'
        + '</div>';
    }

    html += '<div class="freshness-panel__row">'
      + '<span class="freshness-panel__row-label">Sell</span>'
      + '<span class="freshness-panel__row-time freshness-panel__row-time--' + sellStatus + '">'
      + timeAgo(info.latest_sale)
      + '</span>'
      + '</div>'
      + '<div class="freshness-panel__row freshness-panel__row--counts">'
      + '<span class="freshness-panel__row-label">'
      + (src.salesOnly
        ? (info.sale_count || 0).toLocaleString() + ' sales'
        : (info.purchase_count || 0).toLocaleString() + ' / ' + (info.sale_count || 0).toLocaleString())
      + '</span>'
      + '</div>'
      + '</div>'
      + '</div>';
  }

  body.innerHTML = html;
}

// Parses a "YYYY-MM-DD" API label into a timestamp (midnight UTC)
function parseDate(label) {
  return new Date(label + 'T00:00:00Z').getTime();
}

// Generic fetcher for any bot
async function fetchBotData(botId, periodParams) {
  const p = { source: botId, ...periodParams };

  const [summary, chart, topItems, trades] = await Promise.all([
    fetchJSON(analyticsURL('summary', { ...p, compare: 'true' })),
    fetchJSON(analyticsURL('profit-chart', { ...p, granularity: 'daily' })),
    fetchJSON(analyticsURL('top-items', { ...p, limit: '5', sort: 'profit' })),
    fetchJSON(analyticsURL('matched-trades', { ...p, limit: '5' })),
  ]);

  const profitTrend = (chart.labels || []).map((label, i) => ({
    x: parseDate(label),
    y: Math.round((chart.data[i] || 0) * 100),
  }));

  const topItemsMapped = (topItems || []).map(item => ({
    name: item.item_name,
    profit: item.total_profit,
  }));

  const tradesList = Array.isArray(trades) ? trades : (trades.data || trades || []);
  const recentTrades = tradesList.map(t => ({
    item: t.item_name,
    buy: t.buy_price,
    sell: t.sell_price,
    profit: t.profit,
    days: t.days_held,
  }));

  return {
    profit: summary.total_profit,
    revenue: summary.total_sold,
    expenses: summary.total_purchased,
    roi: summary.roi,
    trades: summary.trades_count,
    winRate: summary.win_rate,
    avgHoldDays: summary.avg_hold_days,
    avgProfit: Math.round(summary.avg_profit * 100),
    strictTrades: summary.strict_trades || 0,
    strictProfit: summary.strict_profit || 0,
    strictInvested: summary.strict_invested || 0,
    topItems: topItemsMapped,
    recentTrades: recentTrades,
    profitTrend: profitTrend,
    comparison: summary.comparison || null,
  };
}


/* --- Shared Chart Palette ---------------------------------- */
const CHART_COLORS = {
  csfloat: '#42a5f5',
  dmarket: '#00e676',
  csmoney: '#f06292',
  buff163: '#f4a460',
  youpin: '#ffd54f',
};

function chartDefaults() {
  return {
    chart: {
      background: 'transparent',
      toolbar: { show: false },
      zoom: { enabled: false },
      selection: { enabled: false },
      fontFamily: "'JetBrains Mono', monospace",
      foreColor: '#a3bfb0',
      animations: { enabled: true, easing: 'easeinout', speed: 400 },
    },
    dataLabels: {
      enabled: true,
      formatter: function(v) { return '$' + Math.round(v).toLocaleString('en-US'); },
      style: { fontSize: '10px', fontWeight: 400, colors: ['#dce8e1'] },
      background: { enabled: false },
      offsetY: -4,
    },
    grid: {
      borderColor: 'rgba(255,255,255,0.04)',
      strokeDashArray: 3,
    },
    tooltip: {
      theme: 'dark',
      style: { fontSize: '12px' },
      y: { formatter: function(v) { return '$' + Number(v).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 }); } },
    },
    xaxis: {
      labels: { style: { colors: '#a3bfb0', fontSize: '11px' } },
      axisBorder: { color: 'rgba(255,255,255,0.06)' },
      axisTicks: { color: 'rgba(255,255,255,0.06)' },
    },
    yaxis: {
      labels: {
        style: { colors: '#a3bfb0', fontSize: '11px' },
        formatter: function(v) { return '$' + Math.round(v).toLocaleString('en-US'); },
      },
    },
  };
}

function toDollars(cents) { return Math.round(cents) / 100; }
function trendToDollars(data) { return data.map(function(pt) { return { x: pt.x, y: toDollars(pt.y) }; }); }


/* --- Chart Instance Registry ------------------------------- */
const chartInstances = [];

function destroyAllCharts() {
  chartInstances.forEach(c => { try { c.destroy(); } catch(e) {} });
  chartInstances.length = 0;
}

function createChart(el, opts) {
  const chart = new ApexCharts(el, opts);
  chartInstances.push(chart);
  chart.render();
  return chart;
}


/* --- Period Selector --------------------------------------- */
const PERIOD_DAYS = { '1d': 1, '7d': 7, '30d': 30, '90d': 90, 'all': 365 };

/* --- UI prefs: period / sources / tab — persisted in localStorage ---
 * Values from untrusted localStorage are validated on read (allowlist). */
const PREFS_KEY = 'gws_an_prefs_v1';
function loadPrefs() {
  try { const p = JSON.parse(localStorage.getItem(PREFS_KEY)); return (p && typeof p === 'object') ? p : {}; }
  catch (e) { return {}; }
}
function savePrefs(patch) {
  try { localStorage.setItem(PREFS_KEY, JSON.stringify(Object.assign(loadPrefs(), patch))); } catch (e) {}
}

// Formats a Date into a datetime-local input string (YYYY-MM-DDThh:mm)
function toDatetimeStr(d) {
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, '0');
  const day = String(d.getDate()).padStart(2, '0');
  const h = String(d.getHours()).padStart(2, '0');
  const min = String(d.getMinutes()).padStart(2, '0');
  return y + '-' + m + '-' + day + 'T' + h + ':' + min;
}

function setDateInputs(days) {
  const dateFrom = document.getElementById('date-from');
  const dateTo = document.getElementById('date-to');
  const now = new Date();
  dateTo.value = toDatetimeStr(now);
  const from = new Date(now);
  from.setDate(from.getDate() - days);
  // For 1D: start of the current day (00:00)
  if (days === 1) {
    from.setHours(0, 0, 0, 0);
  }
  dateFrom.value = toDatetimeStr(from);
}

function getSelectedDays() {
  const dateFrom = document.getElementById('date-from');
  const dateTo = document.getElementById('date-to');
  const from = new Date(dateFrom.value);
  const to = new Date(dateTo.value);
  const diffMs = to - from;
  const days = Math.ceil(diffMs / 86400000);
  return Math.max(days, 1);
}

// Builds the period params object for the API ({period:N} or {from:..., to:...})
function getPeriodParams() {
  const dateFrom = document.getElementById('date-from');
  const dateTo = document.getElementById('date-to');
  return { from: dateFrom.value, to: dateTo.value };
}

function initPeriodSelector() {
  const presetBtns = document.querySelectorAll('.period-selector__btn[data-period]');
  const dateFrom = document.getElementById('date-from');
  const dateTo = document.getElementById('date-to');
  const applyBtn = document.getElementById('date-apply');

  // Restore the period from prefs (allowlist: a preset from PERIOD_DAYS or custom with valid dates).
  (function restorePeriod() {
    const pr = loadPrefs();
    if (pr.period === 'custom' && pr.from && pr.to && !isNaN(Date.parse(pr.from)) && !isNaN(Date.parse(pr.to))) {
      dateFrom.value = pr.from;
      dateTo.value = pr.to;
      presetBtns.forEach(b => b.classList.remove('period-selector__btn--active'));
      applyBtn.classList.add('period-selector__btn--active');
    } else if (typeof pr.period === 'string' && PERIOD_DAYS[pr.period]) {
      setDateInputs(PERIOD_DAYS[pr.period]);
      presetBtns.forEach(b => b.classList.toggle('period-selector__btn--active', b.dataset.period === pr.period));
      applyBtn.classList.remove('period-selector__btn--active');
    } else {
      setDateInputs(30);
    }
  })();

  presetBtns.forEach(btn => {
    btn.addEventListener('click', () => {
      presetBtns.forEach(b => b.classList.remove('period-selector__btn--active'));
      btn.classList.add('period-selector__btn--active');
      applyBtn.classList.remove('period-selector__btn--active');
      const days = PERIOD_DAYS[btn.dataset.period] || 30;
      setDateInputs(days);
      savePrefs({ period: btn.dataset.period });
      renderAll();
    });
  });

  function syncPresetHighlight() {
    const days = getSelectedDays();
    const now = new Date();
    const toVal = new Date(dateTo.value);
    // Treat as "today" if dateTo is within the last hour
    const isToRecent = Math.abs(toVal - now) < 3600000;

    let matched = null;
    if (isToRecent) {
      for (const [period, d] of Object.entries(PERIOD_DAYS)) {
        if (days === d) { matched = period; break; }
      }
    }

    presetBtns.forEach(b => {
      b.classList.toggle('period-selector__btn--active', b.dataset.period === matched);
    });
    applyBtn.classList.toggle('period-selector__btn--active', !matched);
  }

  dateFrom.addEventListener('change', syncPresetHighlight);
  dateTo.addEventListener('change', syncPresetHighlight);

  applyBtn.addEventListener('click', () => {
    if (!dateFrom.value || !dateTo.value) return;
    syncPresetHighlight();
    savePrefs({ period: 'custom', from: dateFrom.value, to: dateTo.value });
    renderAll();
  });
}


/* --- Source Filter ----------------------------------------- */

const ALL_SOURCES = ['csfloat', 'dmarket', 'csmoney', 'buff163', 'youpin'];
let _activeSources = (function () {
  const pr = loadPrefs();
  if (Array.isArray(pr.sources)) {
    const valid = pr.sources.filter(s => ALL_SOURCES.includes(s));
    if (valid.length) return new Set(valid);
  }
  return new Set(ALL_SOURCES);
})();

// Cache of raw data from the last renderAll() for re-rendering on filter change
let _cachedBots = null;
let _cachedGlobalData = null;
let _cachedForecast = null;
let _cachedPurchases = null;
let _cachedBotExtras = null;

function isSourceActive(botId) {
  return _activeSources.size === 0 || _activeSources.has(botId);
}

function getFilteredBots(bots) {
  const filtered = {};
  for (const key of ALL_SOURCES) {
    filtered[key] = isSourceActive(key) ? bots[key] : null;
  }
  return filtered;
}

// Recompute global KPIs from the filtered bots
function computeGlobalFromBots(bots) {
  let profit = 0, revenue = 0, expenses = 0, trades = 0;
  let strictTrades = 0, strictProfit = 0, strictInvested = 0;
  let avgHoldSum = 0, avgHoldCount = 0;
  let compProfitChange = 0, compRoiChange = 0, hasComp = false;
  const allTrends = [];

  for (const key of ALL_SOURCES) {
    const bot = bots[key];
    if (!bot) continue;
    profit += bot.profit || 0;
    revenue += bot.revenue || 0;
    expenses += bot.expenses || 0;
    trades += bot.trades || 0;
    strictTrades += bot.strictTrades || 0;
    strictProfit += bot.strictProfit || 0;
    strictInvested += bot.strictInvested || 0;
    if (bot.avgHoldDays != null) {
      avgHoldSum += bot.avgHoldDays * (bot.trades || 1);
      avgHoldCount += bot.trades || 1;
    }
    if (bot.comparison) {
      hasComp = true;
      compProfitChange += bot.comparison.profit_change || 0;
      compRoiChange += bot.comparison.roi_change || 0;
    }
    if (bot.profitTrend && bot.profitTrend.length > 0) {
      allTrends.push(bot.profitTrend);
    }
  }

  // Merge profit trends (sum by date)
  let profitTrend = [];
  if (allTrends.length > 0) {
    const dateMap = {};
    for (const trend of allTrends) {
      for (const pt of trend) {
        const key = pt.x;
        dateMap[key] = (dateMap[key] || 0) + pt.y;
      }
    }
    profitTrend = Object.entries(dateMap)
      .sort((a, b) => a[0] - b[0])
      .map(([x, y]) => ({ x: Number(x), y }));
  }

  return {
    profit,
    revenue,
    expenses,
    roi: expenses > 0 ? (profit / expenses * 100) : 0,
    trades,
    strictTrades,
    strictProfit,
    strictInvested,
    avgHoldDays: avgHoldCount > 0 ? (avgHoldSum / avgHoldCount) : null,
    comparison: hasComp ? { profit_change: compProfitChange, roi_change: compRoiChange } : null,
    profitTrend,
  };
}

// Merge the forecast summary from per-bot data
function mergeForecastSummaries(botExtras) {
  const merged = {
    total_unsold: 0, with_forecast: 0, without_history: 0,
    total_invested: 0, total_unsold_invested: 0,
    total_expected_sale: 0, unrealized_profit: 0,
  };

  for (const key of ALL_SOURCES) {
    if (!isSourceActive(key)) continue;
    const extra = botExtras[key];
    if (!extra || !extra.forecast || !extra.forecast.summary) continue;
    const s = extra.forecast.summary;
    merged.total_unsold += s.total_unsold || 0;
    merged.with_forecast += s.with_forecast || 0;
    merged.without_history += s.without_history || 0;
    merged.total_invested += s.total_invested || 0;
    merged.total_unsold_invested += s.total_unsold_invested || 0;
    merged.total_expected_sale += s.total_expected_sale || 0;
    merged.unrealized_profit += s.unrealized_profit || 0;
  }

  return { summary: merged };
}

// Merge purchases from per-bot data
function mergePurchasesData(botExtras) {
  const merged = { period: { count: 0, spent: 0 } };
  for (const key of ALL_SOURCES) {
    if (!isSourceActive(key)) continue;
    const extra = botExtras[key];
    if (!extra || !extra.purchases || !extra.purchases.period) continue;
    merged.period.count += extra.purchases.period.count || 0;
    merged.period.spent += extra.purchases.period.spent || 0;
  }
  return merged;
}

function initSourceFilter() {
  const container = document.getElementById('source-filter');
  if (!container) return;

  // Restore chip visual state from _activeSources (may have come from prefs).
  container.querySelectorAll('.source-chip').forEach(function (chip) {
    const on = _activeSources.has(chip.dataset.source);
    chip.classList.toggle('source-chip--active', on);
    chip.setAttribute('aria-pressed', on ? 'true' : 'false');
  });

  container.addEventListener('click', function(e) {
    const chip = e.target.closest('.source-chip');
    if (!chip) return;

    const source = chip.dataset.source;
    if (_activeSources.has(source)) {
      // Don't allow disabling the last source
      if (_activeSources.size <= 1) return;
      _activeSources.delete(source);
      chip.classList.remove('source-chip--active');
      chip.setAttribute('aria-pressed', 'false');
    } else {
      _activeSources.add(source);
      chip.classList.add('source-chip--active');
      chip.setAttribute('aria-pressed', 'true');
    }

    savePrefs({ sources: Array.from(_activeSources) });
    reRenderWithSources();
  });
}

function reRenderWithSources() {
  if (!_cachedBots) return;

  const allActive = _activeSources.size === ALL_SOURCES.length;
  const filteredBots = getFilteredBots(_cachedBots);

  // Global: if everything is on, use the backend original; otherwise recompute
  const globalData = allActive
    ? _cachedGlobalData
    : computeGlobalFromBots(filteredBots);

  // Forecast and purchases: from per-bot data
  const forecast = allActive
    ? _cachedForecast
    : (_cachedBotExtras ? mergeForecastSummaries(_cachedBotExtras) : null);

  const purchases = allActive
    ? _cachedPurchases
    : (_cachedBotExtras ? mergePurchasesData(_cachedBotExtras) : null);

  doRender(filteredBots, globalData, forecast, purchases, _cachedBotExtras);
  renderAgingCapital(); // re-filter by source from cache (no refetch)
}

/* --- Populate KPI Cards ------------------------------------ */

// Global store of forecast data for mode switching
let _forecastData = null;

function populateKPIs(global, forecast, purchases) {
  // Total Profit
  document.getElementById('kpi-profit').textContent = fmtMoney(global.profit);
  const comp = global.comparison;
  if (comp) {
    const profitChangePct = global.expenses > 0
      ? (comp.profit_change / global.expenses * 100) : 0;
    setChange('kpi-profit-change', profitChangePct);
  } else {
    setChange('kpi-profit-change', 0);
  }

  // Total Profit details: trades count + invested
  const profitDetails = document.getElementById('kpi-profit-details');
  if (profitDetails && global.trades > 0) {
    let detailsHtml =
      global.trades.toLocaleString('en-US') + ' trades &middot; ' +
      fmtMoney(global.expenses) + ' invested';
    // Strict: only trades where both the buy and the sell fall in the period
    if (global.strictTrades > 0 && global.strictTrades !== global.trades) {
      detailsHtml += '<br><span class="kpi-details-muted">' +
        global.strictTrades.toLocaleString('en-US') + ' in period &middot; ' +
        fmtMoney(global.strictProfit) + ' profit &middot; ' +
        fmtMoney(global.strictInvested) + ' invested</span>';
    }
    profitDetails.innerHTML = detailsHtml;
  } else if (profitDetails) {
    profitDetails.textContent = '';
  }

  // ROI
  document.getElementById('kpi-roi').textContent = fmtPct(global.roi);
  if (comp) {
    setChange('kpi-roi-change', comp.roi_change);
  } else {
    setChange('kpi-roi-change', 0);
  }

  // Unrealized Profit (from forecast)
  _forecastData = forecast;
  updateUnrealizedProfit();

  // Purchases (count + amount for the period)
  const purchasesDetails = document.getElementById('kpi-purchases-details');
  if (purchases) {
    const p = purchases.period || {};
    const purchaseCount = p.count || 0;
    document.getElementById('kpi-purchases-count').textContent = purchaseCount.toLocaleString('en-US');
    document.getElementById('kpi-purchases-sum').textContent = fmtMoney(p.spent || 0);

    // Sold count + conversion rate
    if (purchasesDetails && global.trades > 0 && purchaseCount > 0) {
      const soldPct = (global.trades / purchaseCount * 100);
      const avgHold = global.avgHoldDays != null ? Number(global.avgHoldDays).toFixed(1) + 'd avg' : '';
      purchasesDetails.innerHTML =
        global.trades.toLocaleString('en-US') + ' sold (' + fmtPct(soldPct) + ')' +
        (avgHold ? ' &middot; ' + avgHold : '');
    } else if (purchasesDetails) {
      purchasesDetails.textContent = '';
    }
  }
}

// Renders Unrealized Profit from the available data
function renderUnrealizedProfit(forecastSummary, valEl, roiEl, detailsEl) {
  if (!forecastSummary) {
    valEl.textContent = '--';
    roiEl.textContent = 'ROI --';
    if (detailsEl) detailsEl.textContent = '';
    return false; // no data
  }

  const s = forecastSummary;
  const profit = s.unrealized_profit || 0;
  const count = s.with_forecast || 0;

  valEl.textContent = fmtMoney(profit);
  const invested = s.total_unsold_invested || 0;
  const roi = invested > 0 ? (profit / invested * 100) : 0;
  roiEl.textContent = roi.toFixed(1) + '% ROI (' + count + ' items)';

  // Details: unsold count + invested
  if (detailsEl) {
    const unsold = s.total_unsold || 0;
    if (unsold > 0) {
      detailsEl.innerHTML = unsold.toLocaleString('en-US') + ' unsold &middot; ' + fmtMoney(invested) + ' invested';
    } else {
      detailsEl.textContent = '';
    }
  }

  return true; // ok
}

// Updates the global Unrealized Profit (header)
function updateUnrealizedProfit() {
  const valEl = document.getElementById('kpi-unrealized-profit');
  const roiEl = document.getElementById('kpi-unrealized-roi');
  const detailsEl = document.getElementById('kpi-unrealized-details');
  const summary = _forecastData ? _forecastData.summary : null;

  renderUnrealizedProfit(summary, valEl, roiEl, detailsEl);
}

function setChange(id, pct) {
  const el = document.getElementById(id);
  el.textContent = fmtChange(pct);
  el.className = 'kpi-card__change ' +
    (pct >= 0 ? 'kpi-card__change--positive' : 'kpi-card__change--negative');
}

function renderSparkline(containerId, data, color) {
  const el = document.getElementById(containerId);
  if (!el || typeof ApexCharts === 'undefined') return;
  el.innerHTML = '';

  createChart(el, {
    chart: {
      type: 'area',
      height: 28,
      width: 80,
      sparkline: { enabled: true },
      background: 'transparent',
      animations: { enabled: false },
    },
    series: [{ data: data }],
    stroke: { width: 1.5, curve: 'smooth' },
    fill: {
      type: 'gradient',
      gradient: { opacityFrom: 0.3, opacityTo: 0, stops: [0, 100] },
    },
    colors: [color],
    tooltip: { enabled: false },
  });
}


/* --- Profit Trend (Main Chart) ----------------------------- */
function renderProfitTrend(bots) {
  const el = document.getElementById('chart-profit-trend');
  if (!el || typeof ApexCharts === 'undefined') return;

  const series = [];
  const colors = [];
  const widths = [];

  // Collect series only from bots that have data
  const botConfigs = [
    { key: 'csfloat', name: 'CSFloat', color: CHART_COLORS.csfloat },
    { key: 'dmarket', name: 'DMarket', color: CHART_COLORS.dmarket },
    { key: 'csmoney', name: 'CS.Money', color: CHART_COLORS.csmoney },
    { key: 'buff163', name: 'Buff163', color: CHART_COLORS.buff163 },
    { key: 'youpin', name: 'YouPin898', color: CHART_COLORS.youpin },
  ];

  const botSeries = [];
  for (const cfg of botConfigs) {
    const bot = bots[cfg.key];
    if (bot && bot.profitTrend && bot.profitTrend.length > 0) {
      const data = trendToDollars(bot.profitTrend);
      botSeries.push({ name: cfg.name, data, color: cfg.color });
    }
  }

  // Combined series
  if (botSeries.length > 0) {
    const refData = botSeries[0].data;
    const combined = refData.map((pt, i) => {
      let sum = pt.y;
      for (let j = 1; j < botSeries.length; j++) {
        sum += (botSeries[j].data[i] ? botSeries[j].data[i].y : 0);
      }
      return { x: pt.x, y: sum };
    });
    series.push({ name: 'Combined', data: combined });
    colors.push('#dce8e1');
    widths.push(2.5);
  }

  for (const bs of botSeries) {
    series.push({ name: bs.name, data: bs.data });
    colors.push(bs.color);
    widths.push(1.5);
  }

  if (series.length === 0) return;

  const opacityFrom = series.map((_, i) => i === 0 ? 0.15 : 0.08);
  const opacityTo = series.map(() => 0);

  const d = chartDefaults();
  d.chart.type = 'area';
  d.chart.height = 300;
  d.xaxis.type = 'datetime';
  d.tooltip.x = { format: 'dd MMM' };
  _profitTrendChart = createChart(el, {
    ...d,
    series,
    colors,
    stroke: { width: widths, curve: 'smooth' },
    fill: {
      type: 'gradient',
      gradient: { opacityFrom, opacityTo, stops: [0, 100] },
    },
    legend: {
      position: 'top', horizontalAlign: 'right',
      labels: { colors: '#a3bfb0' }, fontSize: '11px',
      fontFamily: "'JetBrains Mono', monospace", markers: { size: 4 },
    },
  });
}


/* --- Profit Trend Chart (realized) ------------------------- */
let _profitTrendChart = null; // current chart instance for Profit Trend

function destroyProfitTrendChart() {
  if (_profitTrendChart) {
    try { _profitTrendChart.destroy(); } catch(e) {}
    // Remove from the global registry
    const idx = chartInstances.indexOf(_profitTrendChart);
    if (idx !== -1) chartInstances.splice(idx, 1);
    _profitTrendChart = null;
  }
}


/* --- Purchase Trend Chart ---------------------------------- */
// Purchases/day (spent per marketplace) + a dashed predicted-profit line (from sales history).
let _purchaseTrendChart = null;
let _purchaseTrendData = null; // { csfloat, dmarket, csmoney, buff163, youpin } — endpoint data

function destroyPurchaseTrendChart() {
  if (_purchaseTrendChart) {
    try { _purchaseTrendChart.destroy(); } catch(e) {}
    const idx = chartInstances.indexOf(_purchaseTrendChart);
    if (idx !== -1) chartInstances.splice(idx, 1);
    _purchaseTrendChart = null;
  }
}

// Fetches purchase-trend across all marketplaces for the period (per-source, like the rest of the analytics).
async function fetchPurchaseTrend(pp) {
  const [cf, dm, csm, bf, yp] = await Promise.all([
    fetchJSON(analyticsURL('purchase-trend', { source: 'csfloat', ...pp })).catch(() => null),
    fetchJSON(analyticsURL('purchase-trend', { source: 'dmarket', ...pp })).catch(() => null),
    fetchJSON(analyticsURL('purchase-trend', { source: 'csmoney', ...pp })).catch(() => null),
    fetchJSON(analyticsURL('purchase-trend', { source: 'buff163', ...pp })).catch(() => null),
    fetchJSON(analyticsURL('purchase-trend', { source: 'youpin', ...pp })).catch(() => null),
  ]);
  return { csfloat: cf, dmarket: dm, csmoney: csm, buff163: bf, youpin: yp };
}

// Renders from _purchaseTrendData honoring the source filter (called in doRender).
function renderPurchaseTrend() {
  const el = document.getElementById('chart-purchase-trend');
  if (!el || typeof ApexCharts === 'undefined') return;
  destroyPurchaseTrendChart();
  el.innerHTML = '';
  const summaryEl = document.getElementById('purchase-trend-summary');
  if (summaryEl) summaryEl.innerHTML = '';

  const data = _purchaseTrendData || {};
  const botConfigs = [
    { data: isSourceActive('csfloat') ? data.csfloat : null, name: 'CSFloat', color: CHART_COLORS.csfloat },
    { data: isSourceActive('dmarket') ? data.dmarket : null, name: 'DMarket', color: CHART_COLORS.dmarket },
    { data: isSourceActive('csmoney') ? data.csmoney : null, name: 'CS.Money', color: CHART_COLORS.csmoney },
    { data: isSourceActive('buff163') ? data.buff163 : null, name: 'Buff163', color: CHART_COLORS.buff163 },
    { data: isSourceActive('youpin') ? data.youpin : null, name: 'YouPin898', color: CHART_COLORS.youpin },
  ];

  // Shared date scale
  const allDatesSet = new Set();
  for (const cfg of botConfigs) {
    if (!cfg.data || !cfg.data.labels) continue;
    cfg.data.labels.forEach(l => allDatesSet.add(l));
  }
  const allDates = Array.from(allDatesSet).sort();
  if (allDates.length === 0) return;
  const dateIdx = {};
  allDates.forEach((d, i) => dateIdx[d] = i);

  // Per-bot spent series
  const botSeries = [];
  for (const cfg of botConfigs) {
    if (!cfg.data || !cfg.data.labels || cfg.data.labels.length === 0) continue;
    const spentArr = new Array(allDates.length).fill(0);
    for (let i = 0; i < cfg.data.labels.length; i++) {
      const idx = dateIdx[cfg.data.labels[i]];
      if (idx !== undefined) spentArr[idx] = (cfg.data.spent || [])[i] || 0;
    }
    botSeries.push({ name: cfg.name, data: allDates.map((d, i) => ({ x: d, y: Math.round(spentArr[i] * 100) / 100 })), color: cfg.color });
  }
  if (botSeries.length === 0) return;

  const series = [];
  const colors = [];
  const widths = [];
  const dashArray = [];

  // Combined (sum of all)
  const combined = allDates.map((d, i) => {
    let sum = 0;
    for (const bs of botSeries) sum += bs.data[i].y;
    return { x: d, y: Math.round(sum * 100) / 100 };
  });
  series.push({ name: 'Combined', data: combined }); colors.push('#dce8e1'); widths.push(2.5); dashArray.push(0);

  for (const bs of botSeries) {
    series.push({ name: bs.name, data: bs.data }); colors.push(bs.color); widths.push(1.5); dashArray.push(0);
  }

  // Predicted Profit — dashed
  const mergedProfit = new Array(allDates.length).fill(0);
  for (const cfg of botConfigs) {
    if (!cfg.data || !cfg.data.labels) continue;
    for (let i = 0; i < cfg.data.labels.length; i++) {
      const idx = dateIdx[cfg.data.labels[i]];
      if (idx !== undefined) mergedProfit[idx] += (cfg.data.profit || [])[i] || 0;
    }
  }
  const predictData = allDates.map((d, i) => ({ x: d, y: Math.round(mergedProfit[i] * 100) / 100 }));
  const predictColor = '#66bb6a';
  series.push({ name: 'Predicted Profit', data: predictData }); colors.push(predictColor); widths.push(2); dashArray.push(6);

  // Summary
  if (summaryEl) {
    let totalCount = 0;
    for (const cfg of botConfigs) {
      if (!cfg.data || !cfg.data.counts) continue;
      for (const c of cfg.data.counts) totalCount += c;
    }
    const totalSpent = combined.reduce((a, pt) => a + pt.y, 0);
    const totalProfit = mergedProfit.reduce((a, b) => a + b, 0);
    const fmtDollars = (v) => '$' + Math.abs(v).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
    summaryEl.innerHTML =
      '<span>' + totalCount + '</span> purchases' +
      ' &rarr; <span>' + fmtDollars(totalSpent) + '</span> spent' +
      ' &rarr; <span style="color:' + (totalProfit >= 0 ? predictColor : '#ff5252') + '">' +
        (totalProfit < 0 ? '-' : '') + fmtDollars(totalProfit) + ' predicted</span>';
  }

  const opacityFrom = series.map((_, i) => i === 0 ? 0.15 : 0.08);
  const opacityTo = series.map(() => 0);

  const d = chartDefaults();
  d.chart.type = 'area';
  d.chart.height = 300;
  d.xaxis.type = 'datetime';
  d.tooltip.x = { format: 'dd MMM' };
  _purchaseTrendChart = createChart(el, {
    ...d,
    series,
    colors,
    stroke: { width: widths, curve: 'smooth', dashArray },
    fill: { type: 'gradient', gradient: { opacityFrom, opacityTo, stops: [0, 100] } },
    legend: {
      position: 'top', horizontalAlign: 'right',
      labels: { colors: '#a3bfb0' }, fontSize: '11px',
      fontFamily: "'JetBrains Mono', monospace", markers: { size: 4 },
    },
  });
}


/* --- Bot Section: Metrics ---------------------------------- */
function populateBotMetrics(botId, data) {
  if (!data) return;
  const prefix = botId;
  const profitEl = document.getElementById(prefix + '-profit');
  const roiEl = document.getElementById(prefix + '-roi');
  const tradesEl = document.getElementById(prefix + '-trades');
  const holdEl = document.getElementById(prefix + '-hold');

  if (profitEl) profitEl.textContent = fmtMoney(data.profit);
  if (roiEl) roiEl.textContent = 'ROI ' + fmtPct(data.roi);
  if (tradesEl) tradesEl.textContent = data.trades;
  if (holdEl) holdEl.textContent = Number(data.avgHoldDays).toFixed(1) + 'd';

  // Profit details: invested amount
  const profitDetails = document.getElementById(prefix + '-profit-details');
  if (profitDetails && data.trades > 0) {
    let detailsHtml = fmtMoney(data.expenses) + ' invested';
    if (data.strictTrades > 0 && data.strictTrades !== data.trades) {
      detailsHtml += '<br><span class="kpi-details-muted">' +
        data.strictTrades.toLocaleString('en-US') + ' in period &middot; ' +
        fmtMoney(data.strictProfit) + ' profit</span>';
    }
    profitDetails.innerHTML = detailsHtml;
  } else if (profitDetails) {
    profitDetails.textContent = '';
  }
}


/* --- Bot Forecast + Purchases ------------------------------ */
// Per-bot forecast data for mode switching
const _botForecasts = {};

function populateBotForecast(botId, extra, botData) {
  if (!extra) return;

  // Unrealized Profit
  const forecast = extra.forecast;
  _botForecasts[botId] = forecast;
  updateBotUnrealizedProfit(botId);

  // Purchases
  const purchases = extra.purchases;
  if (purchases) {
    const p = purchases.period || {};
    const purchaseCount = p.count || 0;
    const countEl = document.getElementById(botId + '-purchases-count');
    const sumEl = document.getElementById(botId + '-purchases-sum');
    if (countEl) countEl.textContent = purchaseCount.toLocaleString('en-US');
    if (sumEl) sumEl.textContent = fmtMoney(p.spent || 0);

    // Sold count + conversion + avg hold
    const detailsEl = document.getElementById(botId + '-purchases-details');
    if (detailsEl && botData && botData.trades > 0 && purchaseCount > 0) {
      const soldPct = (botData.trades / purchaseCount * 100);
      const avgHold = botData.avgHoldDays != null ? Number(botData.avgHoldDays).toFixed(1) + 'd avg' : '';
      detailsEl.innerHTML =
        botData.trades.toLocaleString('en-US') + ' sold (' + fmtPct(soldPct) + ')' +
        (avgHold ? ' &middot; ' + avgHold : '');
    } else if (detailsEl) {
      detailsEl.textContent = '';
    }
  }
}

function updateBotUnrealizedProfit(botId) {
  const valEl = document.getElementById(botId + '-unrealized-profit');
  const roiEl = document.getElementById(botId + '-unrealized-roi');
  const detailsEl = document.getElementById(botId + '-unrealized-details');
  if (!valEl || !roiEl) return;

  const forecast = _botForecasts[botId];
  const summary = forecast ? forecast.summary : null;

  renderUnrealizedProfit(summary, valEl, roiEl, detailsEl);
}


/* --- Top Items Bar Charts ---------------------------------- */
function renderTopItems(containerId, items, color) {
  const el = document.getElementById(containerId);
  if (!el || typeof ApexCharts === 'undefined' || !items || items.length === 0) return;

  const names = items.map(i => {
    const parts = i.name.split(' | ');
    return parts.length > 1 ? parts[1] : parts[0];
  });

  const d = chartDefaults();
  d.chart.type = 'bar';
  d.chart.height = 200;
  d.xaxis.categories = names;
  d.yaxis = { labels: { style: { colors: '#a3bfb0', fontSize: '11px' } } };
  createChart(el, {
    ...d,
    series: [{ name: 'Profit', data: items.map(i => toDollars(i.profit)) }],
    colors: [color],
    plotOptions: { bar: { horizontal: true, borderRadius: 3, barHeight: '60%' } },
  });
}


/* --- Daily Profit Area Charts ------------------------------ */
function renderDailyProfit(containerId, trendData, color) {
  const el = document.getElementById(containerId);
  if (!el || typeof ApexCharts === 'undefined' || !trendData || trendData.length === 0) return;

  const d = chartDefaults();
  d.chart.type = 'area';
  d.chart.height = 200;
  d.xaxis.type = 'datetime';
  d.tooltip.x = { format: 'dd MMM' };
  createChart(el, {
    ...d,
    series: [{ name: 'Daily Profit', data: trendToDollars(trendData) }],
    colors: [color],
    stroke: { width: 2, curve: 'smooth' },
    fill: { type: 'gradient', gradient: { opacityFrom: 0.2, opacityTo: 0, stops: [0, 100] } },
  });
}


/* --- Recent Trades Tables ---------------------------------- */
function populateTrades(tbodyId, trades) {
  const tbody = document.getElementById(tbodyId);
  if (!tbody) return;

  tbody.innerHTML = '';
  if (!trades || trades.length === 0) {
    const tr = document.createElement('tr');
    tr.innerHTML = '<td colspan="5" style="text-align:center;opacity:0.5">No trades</td>';
    tbody.appendChild(tr);
    return;
  }
  trades.forEach(t => {
    const tr = document.createElement('tr');
    const cls = t.profit >= 0 ? 'data-table__profit--positive' : 'data-table__profit--negative';
    const sign = t.profit >= 0 ? '+' : '';
    tr.innerHTML =
      '<td>' + skinCell(t.item, skinIco(t.item) + escapeHtml(t.item)) + '</td>' +
      '<td>' + fmtMoney(t.buy) + '</td>' +
      '<td>' + fmtMoney(t.sell) + '</td>' +
      '<td class="' + cls + '">' + sign + fmtMoney(t.profit) + '</td>' +
      '<td>' + t.days + 'd</td>';
    tbody.appendChild(tr);
  });
}

// Skin icon to the left of the name (via the shared skin-img.js module).
function skinIco(name) {
  return window.SkinImg ? window.SkinImg.iconHtml(name) : '';
}

// Escaping for an HTML attribute value (for data-skin-name).
function escAttr(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;').replace(/"/g, '&quot;')
    .replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

// Skin cell: a wrapper with data-skin-name (hover preview + click-to-search) + inner HTML.
function skinCell(name, innerHtml) {
  return '<span class="skin-cell" data-skin-name="' + escAttr(name) + '">' + innerHtml + '</span>';
}

// Clicking a skin cell → fill the name into the table search (reuses the debounced input flow).
function wireSkinClickToSearch(tbodyId, searchId) {
  const tbody = document.getElementById(tbodyId);
  const search = document.getElementById(searchId);
  if (!tbody || !search) return;
  tbody.addEventListener('click', function (e) {
    const cell = e.target.closest('.skin-cell[data-skin-name]');
    if (!cell) return;
    search.value = cell.getAttribute('data-skin-name');
    search.dispatchEvent(new Event('input', { bubbles: true }));
    search.focus();
  });
}

/* --- CSV export ------------------------------------------------ */
// CSV cell. Numbers as-is (valid for -5.00 etc.). Text is guarded against
// CSV injection (leading = + - @ tab/CR → prefix ') and escapes quotes/commas/newlines.
function csvCell(v) {
  if (typeof v === 'number') return Number.isFinite(v) ? String(v) : '';
  let s = (v == null) ? '' : String(v);
  if (/^[=+\-@\t\r]/.test(s)) s = "'" + s;
  if (/[",\n\r]/.test(s)) s = '"' + s.replace(/"/g, '""') + '"';
  return s;
}
function buildCSV(header, rows) {
  const out = [header.map(csvCell).join(',')];
  for (const r of rows) out.push(r.map(csvCell).join(','));
  return out.join('\r\n');
}
function downloadCSV(filename, text) {
  const blob = new Blob(['﻿' + text], { type: 'text/csv;charset=utf-8;' }); // BOM → Excel reads UTF-8
  const a = document.createElement('a');
  a.href = URL.createObjectURL(blob);
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  setTimeout(function () { URL.revokeObjectURL(a.href); a.remove(); }, 0);
}
function csvDateStamp() {
  const d = new Date();
  return d.getFullYear() + String(d.getMonth() + 1).padStart(2, '0') + String(d.getDate()).padStart(2, '0');
}
function cents(v) { return v != null ? v / 100 : ''; }

async function exportPurchasesCSV() {
  const btn = document.getElementById('purchases-export');
  if (btn) btn.disabled = true;
  try {
    const params = Object.assign({ source: _purchasesSource }, getPeriodParams(), {
      limit: '1000000', offset: '0', sort: _purchasesSort, order: _purchasesOrder,
    });
    if (_purchasesSearch) params.search = _purchasesSearch;
    if (_purchasesStatus) params.status = _purchasesStatus;
    const resp = await fetch(analyticsURL('purchases-list', params), { credentials: 'same-origin' });
    if (!resp.ok) throw new Error('HTTP ' + resp.status);
    const items = (await resp.json()).data || [];
    const header = ['Item', 'Source', 'Price', 'Float', 'Date', 'Account', 'Status', 'Profit'];
    const rows = items.map(function (p) {
      const profitCents = p.status === 'sold' ? p.actual_profit : p.unrealized_profit;
      return [
        p.item_name || '', p.source || '', cents(p.price),
        p.float_value != null ? Number(p.float_value) : '',
        p.created_at || '', p.account_name || p.account_id || '',
        p.status || '', cents(profitCents),
      ];
    });
    downloadCSV('gws-purchases-' + csvDateStamp() + '.csv', buildCSV(header, rows));
  } catch (e) {
    console.error('[GWS] export purchases:', e);
    alert('Export failed: ' + (e.message || e));
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function exportSalesCSV() {
  const btn = document.getElementById('sales-export');
  if (btn) btn.disabled = true;
  try {
    const params = Object.assign({ source: 'all' }, getPeriodParams(), {
      limit: '1000000', offset: '0', sort: _salesSort, order: _salesOrder,
    });
    if (_salesSearch) params.search = _salesSearch;
    if (_salesSource) params.source_filter = _salesSource;
    if (_salesBuySource) params.purchase_source = _salesBuySource;
    const resp = await fetch(analyticsURL('sales-list', params), { credentials: 'same-origin' });
    if (!resp.ok) throw new Error('HTTP ' + resp.status);
    const items = (await resp.json()).data || [];
    const header = ['Item', 'BuySource', 'SellSource', 'Buy', 'Sell', 'Profit', 'ROI%', 'Float', 'Date', 'Account', 'DaysHeld'];
    const rows = items.map(function (s) {
      return [
        s.item_name || '', s.purchase_source || '', s.sale_source || '',
        cents(s.buy_price), cents(s.sell_price), cents(s.profit),
        s.profit_pct != null ? s.profit_pct : '',
        s.float_value != null ? Number(s.float_value) : '',
        s.sale_date || '', s.sale_account_name || s.purchase_account_name || '',
        s.days_held != null ? s.days_held : '',
      ];
    });
    downloadCSV('gws-sales-' + csvDateStamp() + '.csv', buildCSV(header, rows));
  } catch (e) {
    console.error('[GWS] export sales:', e);
    alert('Export failed: ' + (e.message || e));
  } finally {
    if (btn) btn.disabled = false;
  }
}

function escapeHtml(str) {
  const div = document.createElement('div');
  div.textContent = str;
  return div.innerHTML;
}


/* --- Revenue Donut ----------------------------------------- */
let _donutBots = null;
let _donutMode = 'sold';

function renderRevenueDonut(bots, mode) {
  _donutBots = bots;
  _donutMode = mode || 'sold';

  const el = document.getElementById('chart-revenue-donut');
  if (!el || typeof ApexCharts === 'undefined') return;
  el.innerHTML = '';

  const configs = [
    { key: 'csfloat', name: 'CSFloat', color: CHART_COLORS.csfloat },
    { key: 'dmarket', name: 'DMarket', color: CHART_COLORS.dmarket },
    { key: 'csmoney', name: 'CS.Money', color: CHART_COLORS.csmoney },
    { key: 'buff163', name: 'Buff163', color: CHART_COLORS.buff163 },
    { key: 'youpin', name: 'YouPin898', color: CHART_COLORS.youpin },
  ];

  const series = [];
  const labels = [];
  const colors = [];
  const totalLabel = _donutMode === 'profit' ? 'Total Profit' : 'Total Sold';
  for (const cfg of configs) {
    const bot = bots[cfg.key];
    if (!bot) continue;
    const val = _donutMode === 'profit' ? bot.profit : bot.revenue;
    if (val > 0) {
      series.push(toDollars(val));
      labels.push(cfg.name);
      colors.push(cfg.color);
    }
  }

  if (series.length === 0) return;

  createChart(el, {
    chart: {
      type: 'donut', height: 260, background: 'transparent',
      fontFamily: "'JetBrains Mono', monospace", foreColor: '#a3bfb0',
      animations: { enabled: true, easing: 'easeinout', speed: 400 },
    },
    series, labels, colors,
    stroke: { width: 0 },
    plotOptions: {
      pie: {
        donut: {
          size: '60%',
          labels: {
            show: true,
            name: { color: '#a3bfb0', fontSize: '12px' },
            value: { color: '#dce8e1', fontSize: '16px', formatter: v => '$' + Number(v).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 }) },
            total: {
              show: true, label: totalLabel, color: '#a3bfb0',
              formatter: w => { const t = w.globals.seriesTotals.reduce((a, b) => a + b, 0); return '$' + t.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 }); },
            },
          },
        },
      },
    },
    legend: { position: 'bottom', labels: { colors: '#a3bfb0' }, fontSize: '12px', markers: { size: 5 } },
    tooltip: { theme: 'dark', y: { formatter: v => '$' + Number(v).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 }) } },
    dataLabels: { enabled: false },
  });
}

function initDonutToggle() {
  const toggle = document.getElementById('donut-toggle');
  if (!toggle) return;
  toggle.addEventListener('click', function(e) {
    const btn = e.target.closest('.kpi-mode-btn');
    if (!btn) return;
    toggle.querySelectorAll('.kpi-mode-btn').forEach(b => b.classList.remove('kpi-mode-btn--active'));
    btn.classList.add('kpi-mode-btn--active');
    if (_donutBots) renderRevenueDonut(_donutBots, btn.dataset.mode);
  });
}


/* --- Revenue Split Table ----------------------------------- */
function populateRevenueSplitTable(bots) {
  const tbody = document.getElementById('table-revenue-split');
  if (!tbody) return;

  const configs = [
    { key: 'csfloat', name: 'CSFloat' },
    { key: 'dmarket', name: 'DMarket' },
    { key: 'csmoney', name: 'CS.Money' },
  ];

  let totalRevenue = 0;
  const rows = [];
  for (const cfg of configs) {
    const bot = bots[cfg.key];
    if (bot) {
      totalRevenue += bot.revenue;
      rows.push({
        name: cfg.name,
        revenue: bot.revenue,
        expenses: bot.expenses,
        profit: bot.profit,
        trades: bot.trades,
        roi: bot.roi,
        avgProfit: bot.avgProfit,
        avgHoldDays: bot.avgHoldDays,
      });
    }
  }

  tbody.innerHTML = '';
  rows.forEach(r => {
    const tr = document.createElement('tr');
    const share = totalRevenue > 0 ? (r.revenue / totalRevenue * 100) : 0;
    const profitCls = r.profit >= 0 ? 'data-table__profit--positive' : 'data-table__profit--negative';
    const avgProfitStr = r.trades > 0 ? fmtMoney(r.avgProfit) : '--';
    const avgHoldStr = r.avgHoldDays != null ? Number(r.avgHoldDays).toFixed(1) + 'd' : '--';
    tr.innerHTML =
      '<td>' + r.name + '</td>' +
      '<td>' + fmtMoney(r.revenue) + '</td>' +
      '<td>' + fmtMoney(r.expenses) + '</td>' +
      '<td class="' + profitCls + '">' + fmtMoney(r.profit) + '</td>' +
      '<td>' + fmtPct(r.roi) + '</td>' +
      '<td>' + r.trades + '</td>' +
      '<td>' + avgProfitStr + '</td>' +
      '<td>' + avgHoldStr + '</td>' +
      '<td>' + fmtPct(share) + '</td>';
    tbody.appendChild(tr);
  });
}


/* --- Render All -------------------------------------------- */
let isFirstRender = true;

async function renderAll() {
  const main = document.querySelector('.analytics');

  // Period params from the inputs (from/to)
  const pp = getPeriodParams();

  // Parallel request: 4 sources + global + forecast/purchases (global + per-source)
  const [cf, dm, csm, bf, yp, global, forecast, purchases,
         cfForecast, cfPurchases, dmForecast, dmPurchases,
         csmForecast, csmPurchases, bfForecast, bfPurchases,
         ypForecast, ypPurchases, freshness] = await Promise.all([
    fetchBotData('csfloat', pp).catch(err => { console.warn('[Analytics] CSFloat error:', err.message); return null; }),
    fetchBotData('dmarket', pp).catch(err => { console.warn('[Analytics] DMarket error:', err.message); return null; }),
    fetchBotData('csmoney', pp).catch(err => { console.warn('[Analytics] CS.Money error:', err.message); return null; }),
    fetchBotData('buff163', pp).catch(err => { console.warn('[Analytics] Buff163 error:', err.message); return null; }),
    fetchBotData('youpin', pp).catch(err => { console.warn('[Analytics] YouPin error:', err.message); return null; }),
    fetchBotData('all', pp).catch(err => { console.warn('[Analytics] Global error:', err.message); return null; }),
    fetchJSON(analyticsURL('forecast', { source: 'all', ...pp })).catch(err => { console.warn('[Analytics] Forecast error:', err.message); return null; }),
    fetchJSON(analyticsURL('purchases', { source: 'all', ...pp })).catch(err => { console.warn('[Analytics] Purchases error:', err.message); return null; }),
    fetchJSON(analyticsURL('forecast', { source: 'csfloat', ...pp })).catch(err => { console.warn('[Analytics] CF Forecast error:', err.message); return null; }),
    fetchJSON(analyticsURL('purchases', { source: 'csfloat', ...pp })).catch(err => { console.warn('[Analytics] CF Purchases error:', err.message); return null; }),
    fetchJSON(analyticsURL('forecast', { source: 'dmarket', ...pp })).catch(err => { console.warn('[Analytics] DM Forecast error:', err.message); return null; }),
    fetchJSON(analyticsURL('purchases', { source: 'dmarket', ...pp })).catch(err => { console.warn('[Analytics] DM Purchases error:', err.message); return null; }),
    fetchJSON(analyticsURL('forecast', { source: 'csmoney', ...pp })).catch(err => { console.warn('[Analytics] CSM Forecast error:', err.message); return null; }),
    fetchJSON(analyticsURL('purchases', { source: 'csmoney', ...pp })).catch(err => { console.warn('[Analytics] CSM Purchases error:', err.message); return null; }),
    fetchJSON(analyticsURL('forecast', { source: 'buff163', ...pp })).catch(err => { console.warn('[Analytics] BF Forecast error:', err.message); return null; }),
    fetchJSON(analyticsURL('purchases', { source: 'buff163', ...pp })).catch(err => { console.warn('[Analytics] BF Purchases error:', err.message); return null; }),
    fetchJSON(analyticsURL('forecast', { source: 'youpin', ...pp })).catch(err => { console.warn('[Analytics] YP Forecast error:', err.message); return null; }),
    fetchJSON(analyticsURL('purchases', { source: 'youpin', ...pp })).catch(err => { console.warn('[Analytics] YP Purchases error:', err.message); return null; }),
    fetchDataFreshness(),
  ]);

  // Data Freshness panel (period-independent, render immediately)
  renderFreshnessPanel(freshness);

  // Purchase Trend: period data (per-source), rendered honoring the source filter in doRender.
  _purchaseTrendData = await fetchPurchaseTrend(pp);

  // Per-source extra data
  const botExtras = {
    csfloat: { forecast: cfForecast, purchases: cfPurchases },
    dmarket: { forecast: dmForecast, purchases: dmPurchases },
    csmoney: { forecast: csmForecast, purchases: csmPurchases },
    buff163: { forecast: bfForecast, purchases: bfPurchases },
    youpin: { forecast: ypForecast, purchases: ypPurchases },
  };

  const bots = { csfloat: cf, dmarket: dm, csmoney: csm, buff163: bf, youpin: yp };

  // Global KPIs from source=all (or fallback: sum of sources)
  const globalData = global || {
    profit: (cf ? cf.profit : 0) + (dm ? dm.profit : 0) + (csm ? csm.profit : 0) + (bf ? bf.profit : 0) + (yp ? yp.profit : 0),
    revenue: (cf ? cf.revenue : 0) + (dm ? dm.revenue : 0) + (csm ? csm.revenue : 0) + (bf ? bf.revenue : 0) + (yp ? yp.revenue : 0),
    expenses: (cf ? cf.expenses : 0) + (dm ? dm.expenses : 0) + (csm ? csm.expenses : 0) + (bf ? bf.expenses : 0) + (yp ? yp.expenses : 0),
    roi: 0,
    trades: (cf ? cf.trades : 0) + (dm ? dm.trades : 0) + (csm ? csm.trades : 0) + (bf ? bf.trades : 0) + (yp ? yp.trades : 0),
    strictTrades: (cf ? cf.strictTrades : 0) + (dm ? dm.strictTrades : 0) + (csm ? csm.strictTrades : 0) + (bf ? bf.strictTrades : 0) + (yp ? yp.strictTrades : 0),
    strictProfit: (cf ? cf.strictProfit : 0) + (dm ? dm.strictProfit : 0) + (csm ? csm.strictProfit : 0) + (bf ? bf.strictProfit : 0) + (yp ? yp.strictProfit : 0),
    strictInvested: (cf ? cf.strictInvested : 0) + (dm ? dm.strictInvested : 0) + (csm ? csm.strictInvested : 0) + (bf ? bf.strictInvested : 0) + (yp ? yp.strictInvested : 0),
    comparison: null,
    profitTrend: [],
  };

  if (!global && globalData.expenses > 0) {
    globalData.roi = globalData.profit / globalData.expenses * 100;
  }

  // Cache raw data for the source filter
  _cachedBots = bots;
  _cachedGlobalData = globalData;
  _cachedForecast = forecast;
  _cachedPurchases = purchases;
  _cachedBotExtras = botExtras;

  // Apply the source filter
  const allActive = _activeSources.size === ALL_SOURCES.length;
  const renderBots = allActive ? bots : getFilteredBots(bots);
  const renderGlobal = allActive ? globalData : computeGlobalFromBots(renderBots);
  const renderForecast = allActive ? forecast : mergeForecastSummaries(botExtras);
  const renderPurchases = allActive ? purchases : mergePurchasesData(botExtras);

  // Update Data Source
  const sourceEl = document.getElementById('data-source');
  if (sourceEl) sourceEl.textContent = 'Live Data';

  // Fade-out on period change
  if (!isFirstRender && main) {
    main.classList.add('analytics--updating');
    main.classList.remove('analytics--updated');
    setTimeout(() => {
      doRender(renderBots, renderGlobal, renderForecast, renderPurchases, botExtras);
      main.classList.remove('analytics--updating');
      main.classList.add('analytics--updated');
    }, 150);
    return;
  }

  isFirstRender = false;
  doRender(renderBots, renderGlobal, renderForecast, renderPurchases, botExtras);
}

function doRender(bots, globalData, forecast, purchases, botExtras) {
  destroyAllCharts();
  document.querySelectorAll('.chart-section__chart, .bot-chart-card__chart, .kpi-card__sparkline, #chart-revenue-donut').forEach(el => {
    el.innerHTML = '';
  });

  // Show/hide bot sections and nav items based on the source filter
  const sectionMap = { csfloat: 'section-csfloat', dmarket: 'section-dmarket', csmoney: 'section-csmoney', buff163: 'section-buff163', youpin: 'section-youpin' };
  for (const [key, sectionId] of Object.entries(sectionMap)) {
    const active = isSourceActive(key);
    const sectionEl = document.getElementById(sectionId);
    if (sectionEl) sectionEl.style.display = active ? '' : 'none';
    const navItem = document.querySelector('.section-nav__item[data-section="' + sectionId + '"]');
    if (navItem) navItem.style.display = active ? '' : 'none';
  }

  // KPIs
  populateKPIs(globalData, forecast, purchases);

  // Bot metrics
  populateBotMetrics('csfloat', bots.csfloat);
  populateBotMetrics('dmarket', bots.dmarket);
  populateBotMetrics('csmoney', bots.csmoney);
  populateBotMetrics('buff163', bots.buff163);
  populateBotMetrics('youpin', bots.youpin);

  // Per-bot forecast + purchases
  if (botExtras) {
    populateBotForecast('csfloat', isSourceActive('csfloat') ? botExtras.csfloat : null, bots.csfloat);
    populateBotForecast('dmarket', isSourceActive('dmarket') ? botExtras.dmarket : null, bots.dmarket);
    populateBotForecast('csmoney', isSourceActive('csmoney') ? botExtras.csmoney : null, bots.csmoney);
    populateBotForecast('buff163', isSourceActive('buff163') ? botExtras.buff163 : null, bots.buff163);
    populateBotForecast('youpin', isSourceActive('youpin') ? botExtras.youpin : null, bots.youpin);
  }

  // Trades tables
  populateTrades('table-csfloat-trades', bots.csfloat ? bots.csfloat.recentTrades : []);
  populateTrades('table-dmarket-trades', bots.dmarket ? bots.dmarket.recentTrades : []);
  populateTrades('table-csmoney-trades', bots.csmoney ? bots.csmoney.recentTrades : []);
  populateTrades('table-buff163-trades', bots.buff163 ? bots.buff163.recentTrades : []);
  populateTrades('table-youpin-trades', bots.youpin ? bots.youpin.recentTrades : []);
  populateRevenueSplitTable(bots);

  // Sparklines from the global profit chart (last 12 points)
  if (globalData.profitTrend && globalData.profitTrend.length > 0) {
    const last12 = globalData.profitTrend.slice(-12).map(pt => toDollars(pt.y));
    renderSparkline('kpi-profit-spark', last12, '#00e676');
  }

  // Charts
  if (typeof ApexCharts === 'undefined') return;

  // Profit Trend (realized)
  const profitTrendSummaryEl = document.getElementById('profit-trend-summary');
  if (profitTrendSummaryEl) profitTrendSummaryEl.innerHTML = '';
  renderProfitTrend(bots);

  // Purchase Trend (from _purchaseTrendData, honoring the source filter)
  renderPurchaseTrend();

  if (bots.csfloat) {
    renderTopItems('chart-csfloat-top', bots.csfloat.topItems, CHART_COLORS.csfloat);
    renderDailyProfit('chart-csfloat-daily', bots.csfloat.profitTrend, CHART_COLORS.csfloat);
  }
  if (bots.dmarket) {
    renderTopItems('chart-dmarket-top', bots.dmarket.topItems, CHART_COLORS.dmarket);
    renderDailyProfit('chart-dmarket-daily', bots.dmarket.profitTrend, CHART_COLORS.dmarket);
  }
  if (bots.csmoney) {
    renderTopItems('chart-csmoney-top', bots.csmoney.topItems, CHART_COLORS.csmoney);
    renderDailyProfit('chart-csmoney-daily', bots.csmoney.profitTrend, CHART_COLORS.csmoney);
  }
  if (bots.buff163) {
    renderTopItems('chart-buff163-top', bots.buff163.topItems, CHART_COLORS.buff163);
    renderDailyProfit('chart-buff163-daily', bots.buff163.profitTrend, CHART_COLORS.buff163);
  }
  if (bots.youpin) {
    renderTopItems('chart-youpin-top', bots.youpin.topItems, CHART_COLORS.youpin);
    renderDailyProfit('chart-youpin-daily', bots.youpin.profitTrend, CHART_COLORS.youpin);
  }

  renderRevenueDonut(bots);

  // Refresh the purchases tab if it's active
  if (_activeTab === 'purchases') {
    _purchasesOffset = 0;
    loadPurchases();
  } else {
    _purchasesLoaded = false;
  }

  // Refresh the sales tab if it's active
  if (_activeTab === 'sales') {
    _salesOffset = 0;
    loadSales();
  } else {
    _salesLoaded = false;
  }
}


/* --- Scroll Spy for Section Nav ---------------------------- */
function initScrollSpy() {
  const nav = document.getElementById('section-nav');
  if (!nav) return;

  const items = nav.querySelectorAll('.section-nav__item');
  const sectionIds = Array.from(items).map(a => a.dataset.section);
  const sections = sectionIds.map(id => document.getElementById(id)).filter(Boolean);

  items.forEach(item => {
    item.addEventListener('click', (e) => {
      e.preventDefault();
      if (item.dataset.section === 'section-overview') {
        window.scrollTo({ top: 0, behavior: 'smooth' });
      } else {
        const target = document.getElementById(item.dataset.section);
        if (target) target.scrollIntoView({ behavior: 'smooth', block: 'start' });
      }
    });
  });

  let ticking = false;
  window.addEventListener('scroll', () => {
    if (ticking) return;
    ticking = true;
    requestAnimationFrame(() => {
      const scrollY = window.scrollY + 120;
      let activeId = sectionIds[0];
      for (let i = sections.length - 1; i >= 0; i--) {
        if (sections[i].offsetTop <= scrollY) { activeId = sectionIds[i]; break; }
      }
      items.forEach(item => {
        item.classList.toggle('section-nav__item--active', item.dataset.section === activeId);
      });
      ticking = false;
    });
  });
}


/* --- Tab Switching ----------------------------------------- */
let _activeTab = 'dashboard';

function initTabs() {
  const bar = document.querySelector('.tab-bar');
  if (!bar) return;

  bar.addEventListener('click', function(e) {
    const btn = e.target.closest('.tab-bar__btn');
    if (!btn || btn.dataset.tab === _activeTab) return;

    bar.querySelectorAll('.tab-bar__btn').forEach(b => {
      b.classList.remove('tab-bar__btn--active');
      b.setAttribute('aria-selected', 'false');
    });
    btn.classList.add('tab-bar__btn--active');
    btn.setAttribute('aria-selected', 'true');

    const prev = document.getElementById('tab-' + _activeTab);
    const next = document.getElementById('tab-' + btn.dataset.tab);
    const nav = document.getElementById('section-nav');

    if (prev) prev.classList.remove('tab-content--active');
    _activeTab = btn.dataset.tab;

    // Show/hide the section nav
    if (nav) nav.style.display = _activeTab === 'dashboard' ? '' : 'none';

    if (next) {
      next.classList.add('tab-content--active');
      window.scrollTo({ top: 0 });
    }

    if (_activeTab === 'purchases' && !_purchasesLoaded) {
      loadPurchases();
    }
    if (_activeTab === 'sales' && !_salesLoaded) {
      loadSales();
    }
    if (_activeTab === 'aging' && !_agingLoaded) {
      loadAgingCapital();
    }
    savePrefs({ tab: _activeTab });
  });
}

// Restore the active tab from prefs (via .click() — reuses the whole switching logic).
function restoreTab() {
  const pr = loadPrefs();
  const valid = ['dashboard', 'purchases', 'sales', 'aging'];
  if (typeof pr.tab !== 'string' || !valid.includes(pr.tab) || pr.tab === 'dashboard') return;
  const btn = document.querySelector('.tab-bar__btn[data-tab="' + pr.tab + '"]');
  if (btn) btn.click();
}


/* --- Purchases Tab ----------------------------------------- */
let _purchasesLoaded = false;
let _purchasesSource = 'all';
let _purchasesStatus = '';
let _purchasesSearch = '';
let _purchasesSort = 'date';
let _purchasesOrder = 'desc';
let _purchasesOffset = 0;
let _purchasesTotal = 0;
let _purchasesLoading = false;
const PURCHASES_PAGE_SIZE = 50;

function initPurchasesTab() {
  // Filter by bot
  const botFilters = document.querySelector('.purchases-tab__filters');
  // Filter by status — the second .purchases-tab__filters
  const allFilters = document.querySelectorAll('.purchases-tab__filters');
  const statusFilters = allFilters.length > 1 ? allFilters[1] : null;

  if (botFilters) {
    botFilters.addEventListener('click', function(e) {
      const btn = e.target.closest('.tab-filter__btn[data-source]');
      if (!btn) return;
      botFilters.querySelectorAll('.tab-filter__btn').forEach(b => b.classList.remove('tab-filter__btn--active'));
      btn.classList.add('tab-filter__btn--active');
      _purchasesSource = btn.dataset.source;
      resetAndLoad();
    });
  }

  if (statusFilters) {
    statusFilters.addEventListener('click', function(e) {
      const btn = e.target.closest('.tab-filter__btn[data-status]');
      if (!btn) return;
      statusFilters.querySelectorAll('.tab-filter__btn').forEach(b => b.classList.remove('tab-filter__btn--active'));
      btn.classList.add('tab-filter__btn--active');
      _purchasesStatus = btn.dataset.status;
      resetAndLoad();
    });
  }


  // Debounced search
  const searchInput = document.getElementById('purchases-search');
  let searchTimer = null;
  if (searchInput) {
    searchInput.addEventListener('input', function() {
      clearTimeout(searchTimer);
      searchTimer = setTimeout(function() {
        _purchasesSearch = searchInput.value.trim();
        resetAndLoad();
      }, 300);
    });
  }

  wireSkinClickToSearch('purchases-tab-body', 'purchases-search');
  const pExport = document.getElementById('purchases-export');
  if (pExport) pExport.addEventListener('click', exportPurchasesCSV);

  // Sort on header click
  const thead = document.querySelector('.data-table--purchases thead');
  if (thead) {
    thead.addEventListener('click', function(e) {
      const th = e.target.closest('.sortable');
      if (!th) return;
      const col = th.dataset.sort;
      if (_purchasesSort === col) {
        _purchasesOrder = _purchasesOrder === 'desc' ? 'asc' : 'desc';
      } else {
        _purchasesSort = col;
        _purchasesOrder = col === 'name' ? 'asc' : 'desc';
      }
      // Update header visuals
      thead.querySelectorAll('.sortable').forEach(function(s) {
        s.classList.remove('sortable--active', 'sortable--asc', 'sortable--desc');
      });
      th.classList.add('sortable--active', 'sortable--' + _purchasesOrder);
      resetAndLoad();
    });
  }

  // Infinite scroll
  const wrap = document.getElementById('purchases-table-wrap');
  if (wrap) {
    wrap.addEventListener('scroll', function() {
      if (_purchasesLoading) return;
      const nearBottom = wrap.scrollHeight - wrap.scrollTop - wrap.clientHeight < 200;
      if (nearBottom && _purchasesOffset + PURCHASES_PAGE_SIZE < _purchasesTotal) {
        _purchasesOffset += PURCHASES_PAGE_SIZE;
        loadPurchases(true);
      }
    });
  }
}

function resetAndLoad() {
  _purchasesOffset = 0;
  loadPurchases(false);
}

function fmtProfitWithPct(profit, pct) {
  const cls = profit >= 0 ? 'data-table__profit--positive' : 'data-table__profit--negative';
  const sign = profit >= 0 ? '+' : '';
  let html = '<span class="' + cls + '">' + sign + fmtMoney(profit) + '</span>';
  if (pct != null) {
    html += ' <span style="opacity:0.6">(' + (pct >= 0 ? '+' : '') + pct.toFixed(1) + '%)</span>';
  }
  return html;
}

function renderUnsoldProfit(p) {
  if (p.unrealized_profit == null || p.unrealized_profit === 0) return '--';
  // We used to show predict_sales_count ("6s") — removed, it was confusing. Keep profit + ROI%.
  return fmtProfitWithPct(p.unrealized_profit, p.profit_pct);
}

const SOURCE_MAP = {
  CSF: { label: 'CSF', css: 'csfloat' },
  DM:  { label: 'DM',  css: 'dmarket' },
  CSM: { label: 'CSM', css: 'csmoney' },
  BF:  { label: 'BF',  css: 'buff163' },
  YP:  { label: 'YP',  css: 'youpin' },
};

/* --- Aging Capital — stuck unsold inventory by age ------------
 * Computed FULLY client-side from purchases-list (status=unsold). Ignores the period
 * (old positions are the whole point), but honors the source filter (_activeSources). */
const AGING_BUCKETS = [
  { label: '0–7d',   min: 0,  max: 7,        tone: '' },
  { label: '7–30d',  min: 7,  max: 30,       tone: '' },
  { label: '30–90d', min: 30, max: 90,       tone: 'warn' },
  { label: '90d+',   min: 90, max: Infinity, tone: 'danger' },
];
let _agingRaw = null; // cache of all unsold (all-time); source/search filtering happens at render
let _agingSort = 'age', _agingOrder = 'desc'; // default: oldest on top
let _agingSearch = '', _agingLoaded = false;

// Current aging selection honoring the source and search filters.
function agingFilteredItems() {
  if (!_agingRaw) return [];
  const q = _agingSearch.toLowerCase();
  return _agingRaw.filter(function (p) {
    const full = (SOURCE_MAP[p.source] || {}).css;
    if (full && !_activeSources.has(full)) return false;
    if (q && (p.item_name || '').toLowerCase().indexOf(q) === -1) return false;
    return true;
  });
}

function sortAgingItems(items) {
  const dir = _agingOrder === 'asc' ? 1 : -1;
  const key = _agingSort;
  const val = function (p) {
    switch (key) {
      case 'name': return (p.item_name || '').toLowerCase();
      case 'source': return p.source || '';
      case 'invested': return p.price || 0;
      case 'float': return p.float_value != null ? Number(p.float_value) : Infinity;
      case 'date': return Date.parse(p.created_at) || 0;
      case 'unrealized': return p.unrealized_profit != null ? p.unrealized_profit : -Infinity;
      case 'account': return (p.account_name || p.account_id || '').toLowerCase();
      case 'age': default: return agingDays(p.created_at);
    }
  };
  return items.slice().sort(function (a, b) {
    const va = val(a), vb = val(b);
    if (va < vb) return -dir;
    if (va > vb) return dir;
    return 0;
  });
}

// One-time wiring for the Aging tab: header sorting + search + export.
function initAgingTable() {
  const thead = document.querySelector('.data-table--aging thead');
  if (thead) {
    thead.addEventListener('click', function (e) {
      const th = e.target.closest('.sortable');
      if (!th) return;
      const col = th.dataset.sort;
      if (_agingSort === col) {
        _agingOrder = _agingOrder === 'desc' ? 'asc' : 'desc';
      } else {
        _agingSort = col;
        _agingOrder = (col === 'name' || col === 'source') ? 'asc' : 'desc';
      }
      thead.querySelectorAll('.sortable').forEach(function (s) {
        s.classList.remove('sortable--active', 'sortable--asc', 'sortable--desc');
      });
      th.classList.add('sortable--active', 'sortable--' + _agingOrder);
      renderAgingCapital();
    });
  }

  const search = document.getElementById('aging-search');
  if (search) {
    let t = null;
    search.addEventListener('input', function () {
      clearTimeout(t);
      t = setTimeout(function () { _agingSearch = search.value.trim(); renderAgingCapital(); }, 200);
    });
  }

  const exp = document.getElementById('aging-export');
  if (exp) exp.addEventListener('click', exportAgingCSV);

  wireSkinClickToSearch('aging-tab-body', 'aging-search');
}

function exportAgingCSV() {
  if (!_agingRaw) return;
  const items = sortAgingItems(agingFilteredItems());
  const header = ['Item', 'Source', 'Age', 'Buy', 'Float', 'Unrealized', 'ROI%', 'Account', 'Bought'];
  const rows = items.map(function (p) {
    return [
      p.item_name || '', p.source || '', agingDays(p.created_at),
      cents(p.price), p.float_value != null ? Number(p.float_value) : '',
      cents(p.unrealized_profit),
      p.profit_pct != null ? p.profit_pct : '',
      p.account_name || p.account_id || '', p.created_at || '',
    ];
  });
  downloadCSV('gws-aging-' + csvDateStamp() + '.csv', buildCSV(header, rows));
}

function agingDays(createdAt) {
  const t = Date.parse(createdAt);
  if (isNaN(t)) return 0;
  return Math.max(0, Math.floor((Date.now() - t) / 86400000));
}

async function loadAgingCapital() {
  try {
    const params = {
      source: 'all',
      from: '2015-01-01T00:00', to: toDatetimeStr(new Date()), // all inventory, ignoring the period
      status: 'unsold', sort: 'date', order: 'asc',            // oldest first
      limit: '1000000', offset: '0',
    };
    const resp = await fetch(analyticsURL('purchases-list', params), { credentials: 'same-origin' });
    if (!resp.ok) throw new Error('HTTP ' + resp.status);
    _agingRaw = (await resp.json()).data || [];
  } catch (e) {
    console.error('[GWS] aging capital:', e);
    _agingRaw = [];
  }
  _agingLoaded = true;
  renderAgingCapital();
}

function renderAgingCapital() {
  if (!_agingRaw) return;
  const items = agingFilteredItems();

  const buckets = AGING_BUCKETS.map(function (b) { return Object.assign({}, b, { count: 0, invested: 0 }); });
  let totalInvested = 0, stuckInvested = 0;
  items.forEach(function (p) {
    const age = agingDays(p.created_at);
    const inv = p.price || 0;
    totalInvested += inv;
    if (age >= 30) stuckInvested += inv;
    for (const b of buckets) {
      if (age >= b.min && age < b.max) { b.count++; b.invested += inv; break; }
    }
  });

  const totalEl = document.getElementById('aging-total');
  if (totalEl) {
    totalEl.innerHTML = items.length.toLocaleString('en-US') + ' unsold · ' +
      fmtMoney(totalInvested) + ' invested · ' +
      '<span class="aging-stuck">' + fmtMoney(stuckInvested) + ' stuck (30d+)</span>';
  }

  const bEl = document.getElementById('aging-buckets');
  if (bEl) {
    bEl.innerHTML = buckets.map(function (b) {
      return '<div class="aging-bucket' + (b.tone ? ' aging-bucket--' + b.tone : '') + '">' +
        '<div class="aging-bucket__label">' + b.label + '</div>' +
        '<div class="aging-bucket__val">' + fmtMoney(b.invested) + '</div>' +
        '<div class="aging-bucket__sub">' + b.count + (b.count === 1 ? ' item' : ' items') + '</div>' +
        '</div>';
    }).join('');
  }

  const body = document.getElementById('aging-tab-body');
  if (body) {
    if (!items.length) {
      body.innerHTML = '<tr><td colspan="7" style="text-align:center;opacity:0.5">No unsold inventory</td></tr>';
    } else {
      body.innerHTML = sortAgingItems(items).map(function (p) {
        const age = agingDays(p.created_at);
        const tone = age >= 90 ? 'danger' : age >= 30 ? 'warn' : '';
        const src = SOURCE_MAP[p.source];
        const srcTag = src ? '<span class="source-tag source-tag--' + src.css + '">[' + src.label + ']</span> ' : '';
        const unreal = (p.unrealized_profit != null) ? fmtProfitWithPct(p.unrealized_profit, p.profit_pct) : '--';
        return '<tr>' +
          '<td>' + skinCell(p.item_name || '', srcTag + skinIco(p.item_name) + escapeHtml(p.item_name || '')) + '</td>' +
          '<td>' + fmtMoney(p.price) + '</td>' +
          '<td>' + (p.float_value != null ? Number(p.float_value).toFixed(8) : '--') + '</td>' +
          '<td>' + (p.created_at ? new Date(p.created_at).toLocaleDateString('en-GB', { day: '2-digit', month: '2-digit', year: '2-digit' }) : '--') + '</td>' +
          '<td class="aging-age' + (tone ? ' aging-age--' + tone : '') + '">' + age + 'd</td>' +
          '<td>' + escapeHtml(p.account_name || p.account_id || '--') + '</td>' +
          '<td>' + unreal + '</td>' +
          '</tr>';
      }).join('');
    }
  }

}

function renderPurchaseRow(p) {
  const tr = document.createElement('tr');
  const floatStr = p.float_value != null ? Number(p.float_value).toFixed(8) : '--';
  const dateStr = p.created_at ? new Date(p.created_at).toLocaleDateString('en-GB', { day: '2-digit', month: '2-digit', year: '2-digit' }) : '--';
  const accStr = escapeHtml(p.account_name || p.account_id || '--');

  // Source prefix [CSF] [DM] [BF] [CSM]
  const src = p.source && SOURCE_MAP[p.source];
  const srcTag = src
    ? '<span class="source-tag source-tag--' + src.css + '">[' + src.label + ']</span> '
    : '';

  let statusHtml, profitHtml;
  if (p.status === 'sold') {
    const saleStr = p.sale_price ? ' @ ' + fmtMoney(p.sale_price) : '';
    statusHtml = '<span class="status--sold">Sold' + saleStr + '</span>';
    profitHtml = p.actual_profit != null ? fmtProfitWithPct(p.actual_profit, p.profit_pct) : '--';
  } else if (p.status === 'unsold') {
    statusHtml = '<span class="status--unsold">Unsold</span>';
    profitHtml = renderUnsoldProfit(p);
  } else {
    statusHtml = '<span class="status--no-history">No data</span>';
    profitHtml = '--';
  }

  tr.innerHTML =
    '<td>' + skinCell(p.item_name || '', srcTag + skinIco(p.item_name) + escapeHtml(p.item_name || '')) + '</td>' +
    '<td>' + fmtMoney(p.price) + '</td>' +
    '<td>' + floatStr + '</td>' +
    '<td>' + dateStr + '</td>' +
    '<td>' + accStr + '</td>' +
    '<td>' + statusHtml + '</td>' +
    '<td>' + profitHtml + '</td>';
  return tr;
}

async function loadPurchases(append) {
  const tbody = document.getElementById('purchases-tab-body');
  const totalEl = document.getElementById('purchases-tab-total');
  const loader = document.getElementById('purchases-loader');
  if (!tbody) return;

  _purchasesLoading = true;
  if (loader) loader.style.display = '';

  if (!append) {
    tbody.innerHTML = '';
  }

  try {
    const pp = getPeriodParams();
    const params = {
      source: _purchasesSource,
      ...pp,
      limit: String(PURCHASES_PAGE_SIZE),
      offset: String(_purchasesOffset),
      sort: _purchasesSort,
      order: _purchasesOrder,
    };
    if (_purchasesSearch) params.search = _purchasesSearch;
    if (_purchasesStatus) params.status = _purchasesStatus;

    const url = analyticsURL('purchases-list', params);
    const resp = await fetch(url, { credentials: 'same-origin' });
    if (!resp.ok) throw new Error('HTTP ' + resp.status);
    const json = await resp.json();
    if (json.success === false) throw new Error(json.error || 'API error');

    const items = json.data || [];
    _purchasesTotal = json.total || 0;

    if (totalEl) {
      totalEl.textContent = _purchasesTotal.toLocaleString('en-US') + ' purchases';
    }

    if (items.length === 0 && !append) {
      tbody.innerHTML = '<tr><td colspan="7" style="text-align:center;opacity:0.5">No purchases</td></tr>';
    }

    items.forEach(function(p) {
      tbody.appendChild(renderPurchaseRow(p));
    });

    _purchasesLoaded = true;
  } catch (err) {
    if (!append) {
      tbody.innerHTML = '<tr><td colspan="7" style="text-align:center;color:#ff3d57">Error: ' + escapeHtml(err.message) + '</td></tr>';
    }
  } finally {
    _purchasesLoading = false;
    if (loader) loader.style.display = 'none';
  }
}


/* --- Sales Tab --------------------------------------------- */
let _salesLoaded = false;
let _salesBuySource = '';
let _salesSource = '';
let _salesSearch = '';
let _salesSort = 'date';
let _salesOrder = 'desc';
let _salesOffset = 0;
let _salesTotal = 0;
let _salesLoading = false;
const SALES_PAGE_SIZE = 50;

function initSalesTab() {
  const tab = document.querySelector('.sales-tab');
  if (!tab) return;

  // Filter by buy source (From)
  const buySourceFilters = tab.querySelector('[data-filter="buy-source"]');
  if (buySourceFilters) {
    buySourceFilters.addEventListener('click', function(e) {
      const btn = e.target.closest('.tab-filter__btn[data-buy-source]');
      if (!btn) return;
      buySourceFilters.querySelectorAll('.tab-filter__btn').forEach(function(b) { b.classList.remove('tab-filter__btn--active'); });
      btn.classList.add('tab-filter__btn--active');
      _salesBuySource = btn.dataset.buySource;
      resetAndLoadSales();
    });
  }

  // Filter by sell source (To)
  const sellSourceFilters = tab.querySelector('[data-filter="sell-source"]');
  if (sellSourceFilters) {
    sellSourceFilters.addEventListener('click', function(e) {
      const btn = e.target.closest('.tab-filter__btn[data-sell-source]');
      if (!btn) return;
      sellSourceFilters.querySelectorAll('.tab-filter__btn').forEach(function(b) { b.classList.remove('tab-filter__btn--active'); });
      btn.classList.add('tab-filter__btn--active');
      _salesSource = btn.dataset.sellSource;
      resetAndLoadSales();
    });
  }

  // Debounced search
  const searchInput = document.getElementById('sales-search');
  let searchTimer = null;
  if (searchInput) {
    searchInput.addEventListener('input', function() {
      clearTimeout(searchTimer);
      searchTimer = setTimeout(function() {
        _salesSearch = searchInput.value.trim();
        resetAndLoadSales();
      }, 300);
    });
  }

  wireSkinClickToSearch('sales-tab-body', 'sales-search');
  const sExport = document.getElementById('sales-export');
  if (sExport) sExport.addEventListener('click', exportSalesCSV);

  // Sort on header click
  const thead = document.querySelector('.data-table--sales thead');
  if (thead) {
    thead.addEventListener('click', function(e) {
      const th = e.target.closest('.sortable');
      if (!th) return;
      const col = th.dataset.sort;
      if (_salesSort === col) {
        _salesOrder = _salesOrder === 'desc' ? 'asc' : 'desc';
      } else {
        _salesSort = col;
        _salesOrder = col === 'name' ? 'asc' : 'desc';
      }
      thead.querySelectorAll('.sortable').forEach(function(s) {
        s.classList.remove('sortable--active', 'sortable--asc', 'sortable--desc');
      });
      th.classList.add('sortable--active', 'sortable--' + _salesOrder);
      resetAndLoadSales();
    });
  }

  // Infinite scroll
  const wrap = document.getElementById('sales-table-wrap');
  if (wrap) {
    wrap.addEventListener('scroll', function() {
      if (_salesLoading) return;
      const nearBottom = wrap.scrollHeight - wrap.scrollTop - wrap.clientHeight < 200;
      if (nearBottom && _salesOffset + SALES_PAGE_SIZE < _salesTotal) {
        _salesOffset += SALES_PAGE_SIZE;
        loadSales(true);
      }
    });
  }
}

function resetAndLoadSales() {
  _salesOffset = 0;
  loadSales(false);
}

function renderSaleRow(s) {
  const tr = document.createElement('tr');
  const floatStr = s.float_value != null ? Number(s.float_value).toFixed(8) : '--';
  const dateStr = s.sale_date ? new Date(s.sale_date).toLocaleDateString('en-GB', { day: '2-digit', month: '2-digit', year: '2-digit' }) : '--';
  const accStr = escapeHtml(s.sale_account_name || s.purchase_account_name || s.sale_account || s.purchase_account || '--');

  // Source tags: [CSF] → [DM], each in its own color
  const buySrc = s.purchase_source && SOURCE_MAP[s.purchase_source];
  const sellSrc = s.sale_source && SOURCE_MAP[s.sale_source];
  let srcTag = '';
  if (buySrc || sellSrc) {
    const buyTag = buySrc ? '<span class="source-tag source-tag--' + buySrc.css + '">[' + buySrc.label + ']</span>' : '';
    const sellTag = sellSrc ? '<span class="source-tag source-tag--' + sellSrc.css + '">[' + sellSrc.label + ']</span>' : '';
    srcTag = buyTag + '<span class="source-arrow">\u2192</span>' + sellTag + ' ';
  }

  const profitHtml = fmtProfitWithPct(s.profit, s.profit_pct);

  tr.innerHTML =
    '<td>' + skinCell(s.item_name || '', srcTag + skinIco(s.item_name) + escapeHtml(s.item_name || '')) + '</td>' +
    '<td>' + fmtMoney(s.buy_price) + '</td>' +
    '<td>' + fmtMoney(s.sell_price) + '</td>' +
    '<td>' + profitHtml + '</td>' +
    '<td>' + floatStr + '</td>' +
    '<td>' + dateStr + '</td>' +
    '<td>' + accStr + '</td>' +
    '<td>' + (s.days_held != null ? s.days_held + 'd' : '--') + '</td>';
  return tr;
}

async function loadSales(append) {
  const tbody = document.getElementById('sales-tab-body');
  const totalEl = document.getElementById('sales-tab-total');
  const loader = document.getElementById('sales-loader');
  if (!tbody) return;

  _salesLoading = true;
  if (loader) loader.style.display = '';

  if (!append) {
    tbody.innerHTML = '';
  }

  try {
    const pp = getPeriodParams();
    const params = {
      source: 'all',
      ...pp,
      limit: String(SALES_PAGE_SIZE),
      offset: String(_salesOffset),
      sort: _salesSort,
      order: _salesOrder,
    };
    if (_salesSearch) params.search = _salesSearch;
    if (_salesSource) params.source_filter = _salesSource;
    if (_salesBuySource) params.purchase_source = _salesBuySource;

    const url = analyticsURL('sales-list', params);
    const resp = await fetch(url, { credentials: 'same-origin' });
    if (!resp.ok) throw new Error('HTTP ' + resp.status);
    const json = await resp.json();
    if (json.success === false) throw new Error(json.error || 'API error');

    const items = json.data || [];
    _salesTotal = json.total || 0;

    if (totalEl) {
      const sumBuy = json.sum_buy || 0;
      const sumProfit = json.sum_profit || 0;
      const roi = json.roi || 0;
      const profitClass = sumProfit >= 0 ? 'sales-tab__stat--pos' : 'sales-tab__stat--neg';
      const sign = sumProfit >= 0 ? '+' : '';
      const roiSign = roi >= 0 ? '+' : '';
      totalEl.innerHTML =
        '<span class="sales-tab__stat sales-tab__stat--count" title="Trades count">' + _salesTotal.toLocaleString('en-US') + '</span>' +
        '<span class="sales-tab__stat" title="Total buy cost">' + fmtMoney(sumBuy) + '</span>' +
        '<span class="sales-tab__stat ' + profitClass + '" title="Total net profit">' + sign + fmtMoney(sumProfit) + '</span>' +
        '<span class="sales-tab__stat ' + profitClass + '" title="ROI = profit / buy">' + roiSign + roi.toFixed(2) + '%</span>';
    }

    if (items.length === 0 && !append) {
      tbody.innerHTML = '<tr><td colspan="8" style="text-align:center;opacity:0.5">No sales</td></tr>';
    }

    items.forEach(function(s) {
      tbody.appendChild(renderSaleRow(s));
    });

    _salesLoaded = true;
  } catch (err) {
    if (!append) {
      tbody.innerHTML = '<tr><td colspan="8" style="text-align:center;color:#ff3d57">Error: ' + escapeHtml(err.message) + '</td></tr>';
    }
  } finally {
    _salesLoading = false;
    if (loader) loader.style.display = 'none';
  }
}




/* --- Init -------------------------------------------------- */
function init() {
  fetchMe();
  initPeriodSelector();
  initSourceFilter();
  initDonutToggle();
  initTabs();
  initFreshnessToggle();
  initPurchasesTab();
  initSalesTab();
  initAgingTable();
  renderAll();
  restoreTab(); // after tabs are initialized — switch to the saved one (lazy-loads the tab)
}

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', () => { init(); initScrollSpy(); });
} else {
  init();
  initScrollSpy();
}
