  'use strict';

  // Prod sources — 4 platform's user actually trades on.
  // id — analytics source key (lowercase), prefix — Source field in records (uppercase).
  const SOURCES = [
    { id: 'csfloat', prefix: 'CSF', name: 'CSFloat',  color: '#42a5f5', desc: 'CSFloat marketplace' },
    { id: 'dmarket', prefix: 'DM',  name: 'DMarket',  color: '#00e676', desc: 'DMarket marketplace' },
    { id: 'csmoney', prefix: 'CSM', name: 'CS.Money', color: '#f06292', desc: 'CS.Money marketplace' },
    { id: 'buff163', prefix: 'BF',  name: 'Buff163',  color: '#ffab00', desc: 'Buff163 marketplace' },
    { id: 'youpin',  prefix: 'YP',  name: 'YouPin898', color: '#ffd54f' },
  ];

  const STORAGE_KEY = 'gws_disabled_sources';

  // Sale fees (per-source %, keyed by Source prefix) — server-side, /api/fees.
  // Changes are sent via a debounced PUT.
  let saleFees = {}; // { CSF: 2.0, DM: 5.0, CSM: 0.0, BF: 2.5 }

  function authHeaders() {
    return { 'X-API-Key': localStorage.getItem('gws_api_key') || '' };
  }

  async function loadSaleFees() {
    try {
      const resp = await fetch('/api/fees', { headers: authHeaders() });
      if (!resp.ok) return;
      const json = await resp.json();
      saleFees = (json.data && json.data.pct) || {};
    } catch (e) { console.warn('loadSaleFees:', e); }
  }

  let _feesSaveTimer = null;
  function scheduleFeesSave() {
    clearTimeout(_feesSaveTimer);
    _feesSaveTimer = setTimeout(async () => {
      try {
        const resp = await fetch('/api/fees', {
          method: 'PUT',
          headers: Object.assign({ 'Content-Type': 'application/json' }, authHeaders()),
          body: JSON.stringify({ pct: saleFees })
        });
        if (!resp.ok) {
          console.warn('Save fees failed:', resp.status);
          return;
        }
        showSaved();
      } catch (e) { console.warn('Save fees error:', e); }
    }, 400); // debounce
  }

  function getDisabledSources() {
    try {
      const raw = localStorage.getItem(STORAGE_KEY);
      return raw ? JSON.parse(raw) : [];
    } catch { return []; }
  }

  function saveDisabledSources(disabled) {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(disabled));
  }

  function render() {
    const list = document.getElementById('source-list');
    const disabled = new Set(getDisabledSources());

    list.innerHTML = '';

    for (const src of SOURCES) {
      const enabled = !disabled.has(src.id);

      const item = document.createElement('div');
      item.className = 'source-item' + (enabled ? '' : ' source-item--disabled');

      const info = document.createElement('div');
      info.className = 'source-item__info';

      const dot = document.createElement('div');
      dot.className = 'source-item__dot';
      dot.style.background = src.color;
      info.appendChild(dot);

      const textWrap = document.createElement('div');
      const nameEl = document.createElement('div');
      nameEl.className = 'source-item__name';
      nameEl.textContent = src.name;
      textWrap.appendChild(nameEl);
      info.appendChild(textWrap);

      item.appendChild(info);

      // Right-side container: fee input + toggle.
      const rightWrap = document.createElement('div');
      rightWrap.style.cssText = 'display:flex;align-items:center;gap:14px';

      // Fee % input — per-source fee, keyed by prefix (CSF/DM/CSM/BF).
      const feeWrap = document.createElement('label');
      feeWrap.style.cssText = 'display:flex;align-items:center;gap:6px;font-size:0.78rem;color:#7a9b8a';
      const feeLbl = document.createElement('span');
      feeLbl.textContent = 'fee';
      const feeInput = document.createElement('input');
      feeInput.type = 'number';
      feeInput.className = 'fee-input';
      feeInput.step = '0.1';
      feeInput.min = '0';
      feeInput.max = '50';
      feeInput.value = (saleFees[src.prefix] != null ? saleFees[src.prefix] : 0).toString();
      feeInput.style.cssText = 'width:54px;padding:4px 6px;background:rgba(255,255,255,0.05);border:1px solid rgba(255,255,255,0.1);border-radius:6px;color:#dce8e1;font-family:JetBrains Mono,monospace;font-size:0.82rem;text-align:right';
      feeInput.title = 'Fee percentage subtracted from sale price for profit/forecast calculations';
      feeInput.addEventListener('input', () => {
        let v = parseFloat(feeInput.value);
        if (isNaN(v) || v < 0) v = 0;
        if (v > 50) v = 50;
        saleFees[src.prefix] = v;
        scheduleFeesSave();
      });
      const feeSuffix = document.createElement('span');
      feeSuffix.textContent = '%';
      feeWrap.appendChild(feeLbl);
      feeWrap.appendChild(feeInput);
      feeWrap.appendChild(feeSuffix);
      rightWrap.appendChild(feeWrap);

      const toggle = document.createElement('label');
      toggle.className = 'toggle';
      const input = document.createElement('input');
      input.type = 'checkbox';
      input.checked = enabled;
      input.addEventListener('change', () => {
        const d = new Set(getDisabledSources());
        if (input.checked) {
          d.delete(src.id);
        } else {
          d.add(src.id);
        }
        saveDisabledSources([...d]);
        render();
        showSaved();
      });
      const slider = document.createElement('span');
      slider.className = 'toggle__slider';
      toggle.appendChild(input);
      toggle.appendChild(slider);
      rightWrap.appendChild(toggle);
      item.appendChild(rightWrap);

      list.appendChild(item);
    }
  }

  let _savedTimeout = null;
  function showSaved() {
    const el = document.getElementById('saved-msg');
    el.classList.add('show');
    clearTimeout(_savedTimeout);
    _savedTimeout = setTimeout(() => el.classList.remove('show'), 3000);
  }

  // ---- Import tokens (browser helper) ----
  // Cookie auth (minting requires a live web session); authHeaders() adds X-API-Key as a fallback.
  async function loadTokens() {
    try {
      const resp = await fetch('/api/auth/import-tokens', { headers: authHeaders() });
      if (!resp.ok) return;
      const json = await resp.json();
      renderTokens((json.data && json.data.tokens) || []);
    } catch (e) { console.warn('loadTokens:', e); }
  }

  function renderTokens(tokens) {
    const list = document.getElementById('token-list');
    list.innerHTML = '';
    if (!tokens.length) {
      const empty = document.createElement('div');
      empty.className = 'source-item__desc';
      empty.textContent = 'No active tokens.';
      list.appendChild(empty);
      return;
    }
    for (const t of tokens) {
      const item = document.createElement('div');
      item.className = 'source-item';

      const info = document.createElement('div');
      info.className = 'source-item__info';
      const txt = document.createElement('div');
      const nameEl = document.createElement('div');
      nameEl.className = 'source-item__name';
      nameEl.textContent = t.label || '(no label)';
      const descEl = document.createElement('div');
      descEl.className = 'source-item__desc';
      const created = t.created_at ? new Date(t.created_at).toLocaleDateString() : '';
      const used = t.last_used ? new Date(t.last_used).toLocaleString() : 'never';
      descEl.textContent = `id ${t.id_hash} · created ${created} · last used ${used}`;
      txt.appendChild(nameEl);
      txt.appendChild(descEl);
      info.appendChild(txt);
      item.appendChild(info);

      const actions = document.createElement('div');
      actions.style.cssText = 'display:flex;gap:8px';

      const renameBtn = document.createElement('button');
      renameBtn.textContent = 'Rename';
      renameBtn.style.cssText = 'background:rgba(255,255,255,0.05);color:#a3bfb0;border:1px solid rgba(255,255,255,0.12);border-radius:6px;padding:6px 12px;cursor:pointer;font-size:0.8rem';
      renameBtn.addEventListener('click', () => renameToken(t.id_hash, t.label || ''));
      actions.appendChild(renameBtn);

      const btn = document.createElement('button');
      btn.textContent = 'Revoke';
      btn.style.cssText = 'background:rgba(255,107,107,0.12);color:#ff6b6b;border:1px solid rgba(255,107,107,0.3);border-radius:6px;padding:6px 12px;cursor:pointer;font-size:0.8rem';
      btn.addEventListener('click', () => revokeToken(t.id_hash));
      actions.appendChild(btn);

      item.appendChild(actions);
      list.appendChild(item);
    }
  }

  async function generateToken() {
    const label = prompt('Label for this token (e.g. "Antik profile 1"):', '');
    if (label === null) return;
    try {
      const resp = await fetch('/api/auth/import-token', {
        method: 'POST',
        headers: Object.assign({ 'Content-Type': 'application/json' }, authHeaders()),
        body: JSON.stringify({ label })
      });
      const json = await resp.json();
      if (!resp.ok) { alert('Error: ' + (json.error || resp.status)); return; }
      const token = (json.data && json.data.token) || '';

      const reveal = document.getElementById('token-reveal');
      reveal.style.display = 'block';
      reveal.innerHTML = '';
      const box = document.createElement('div');
      box.style.cssText = 'padding:14px;background:rgba(16,185,129,0.08);border:1px solid rgba(16,185,129,0.25);border-radius:8px;margin-bottom:16px';
      const lbl = document.createElement('div');
      lbl.className = 'source-item__desc';
      lbl.textContent = 'Copy now — shown only once (click to copy):';
      const code = document.createElement('div');
      code.textContent = token;
      code.style.cssText = 'font-family:JetBrains Mono,monospace;font-size:0.82rem;word-break:break-all;color:#10b981;margin-top:6px;cursor:pointer';
      code.title = 'Click to copy';
      code.addEventListener('click', () => { if (navigator.clipboard) navigator.clipboard.writeText(token); });
      box.appendChild(lbl);
      box.appendChild(code);
      reveal.appendChild(box);

      loadTokens();
    } catch (e) { alert('Error: ' + e); }
  }

  async function renameToken(idHash, currentLabel) {
    const label = prompt('New name for this token (becomes the live-instance name on next sync):', currentLabel);
    if (label === null) return; // cancelled
    try {
      const resp = await fetch('/api/auth/import-tokens/rename', {
        method: 'POST',
        headers: Object.assign({ 'Content-Type': 'application/json' }, authHeaders()),
        body: JSON.stringify({ id_hash: idHash, label: label.trim().slice(0, 64) })
      });
      const json = await resp.json().catch(() => ({}));
      if (!resp.ok) { alert('Error: ' + (json.error || resp.status)); return; }
      loadTokens();
    } catch (e) { alert('Error: ' + e); }
  }

  async function revokeToken(idHash) {
    if (!confirm('Revoke this token? The extension using it will stop syncing.')) return;
    try {
      const resp = await fetch('/api/auth/import-tokens/revoke', {
        method: 'POST',
        headers: Object.assign({ 'Content-Type': 'application/json' }, authHeaders()),
        body: JSON.stringify({ id_hash: idHash })
      });
      if (resp.ok) loadTokens();
    } catch (e) { console.warn('revoke:', e); }
  }

  document.getElementById('gen-token-btn').addEventListener('click', generateToken);

  // Load fees from the server first, then render — so the inputs get the right values.
  loadSaleFees().then(render);
  loadTokens();
