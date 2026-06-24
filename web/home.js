/* home.js — public landing page: auth-aware navigation + login.
 *
 * Home is always the first nav tab (logged in or not) — it's static in the markup.
 * Logged out → header shows only Home + a Sign in button.
 * Logged in  → after Home come Accounts/Analytics/SDA/Settings + @login + Logout.
 *
 * Tabs link to the app's current URLs. Once home becomes '/',
 * Accounts moves to '/accounts.html' — change the single link in TABS.
 */
(function () {
  'use strict';

  var TABS = [
    { label: 'Accounts',  href: '/accounts.html' },
    { label: 'Analytics', href: '/analytics.html' },
    { label: 'Settings',  href: '/settings.html' },
  ];

  var nav     = document.getElementById('main-nav');
  var meta    = document.getElementById('header-meta');
  var overlay = document.getElementById('setup-overlay');
  var form    = document.getElementById('setup-form');
  var errBox  = document.getElementById('setup-error');

  /* ---- auth ---- */
  async function fetchMe() {
    try {
      var r = await fetch('/api/auth/me', { credentials: 'same-origin' });
      if (!r.ok) return null;
      var data = await r.json();
      return (data && data.data) ? data.data : data;
    } catch (_) {
      return null;
    }
  }

  async function authLogin(login, key) {
    var r = await fetch('/api/auth/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      credentials: 'same-origin',
      body: JSON.stringify({ login: login, api_key: key }),
    });
    if (!r.ok) {
      var msg = 'Login failed';
      try { var j = await r.json(); msg = (j && (j.error || (j.data && j.data.error))) || msg; } catch (_) {}
      throw new Error(msg);
    }
  }

  async function authLogout() {
    try { await fetch('/api/auth/logout', { method: 'POST', credentials: 'same-origin' }); } catch (_) {}
    window.location.reload();
  }

  /* ---- render authed nav ---- */
  function renderAuthed(me) {
    TABS.forEach(function (t) {
      var a = document.createElement('a');
      a.href = t.href;
      a.className = 'header__nav-pill';
      a.textContent = t.label;
      nav.appendChild(a);
    });

    var name = (me && (me.login || me.name)) ? (me.login || me.name) : 'account';
    meta.innerHTML = '';

    var user = document.createElement('span');
    user.className = 'header__user';
    user.textContent = '@' + name;

    var out = document.createElement('button');
    out.type = 'button';
    out.className = 'acc-btn acc-btn--ghost';
    out.textContent = 'Logout';
    out.addEventListener('click', authLogout);

    meta.appendChild(user);
    meta.appendChild(out);
  }

  /* ---- login overlay ---- */
  function openOverlay() {
    if (errBox) errBox.hidden = true;
    overlay.hidden = false;
    var l = document.getElementById('setup-login');
    if (l) setTimeout(function () { l.focus(); }, 30);
  }
  function closeOverlay() { overlay.hidden = true; }
  function showErr(msg) { errBox.textContent = msg; errBox.hidden = false; }

  function wireButtons() {
    ['signin-btn', 'hero-signin', 'cta-signin'].forEach(function (id) {
      var b = document.getElementById(id);
      if (b) b.addEventListener('click', openOverlay);
    });
    // clicking the overlay background (not the card) closes it
    overlay.addEventListener('click', function (e) {
      if (e.target === overlay) closeOverlay();
    });
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape' && !overlay.hidden) closeOverlay();
    });
  }

  async function handleSubmit(e) {
    e.preventDefault();
    var login = (document.getElementById('setup-login').value || '').trim().toLowerCase();
    var key = (document.getElementById('setup-api-key').value || '').trim();
    if (errBox) errBox.hidden = true;

    if (!/^[a-z0-9_-]{3,32}$/.test(login)) {
      showErr('Login: 3–32 chars, a-z 0-9 _ -. Set it via /setlogin in the bot.');
      return;
    }
    if (!/^[0-9a-f]{64}$/i.test(key)) {
      showErr('API key must be 64 hex characters.');
      return;
    }

    // Logging in from a new IP triggers step-up: the bot asks for confirmation, so the request may hang for up to ~2 min.
    var submitBtn = form ? form.querySelector('button[type="submit"]') : null;
    var prevLabel = submitBtn ? submitBtn.textContent : '';
    if (submitBtn) { submitBtn.disabled = true; submitBtn.textContent = 'Signing in… confirm in Telegram if prompted'; }

    try {
      await authLogin(login, key);
      window.location.href = '/accounts.html';
    } catch (err) {
      var m = (err.message || '').toLowerCase();
      var msg = err.message || 'Login failed';
      if (m.indexOf('invalid login or api key') !== -1) {
        msg = 'Invalid login or key.\n\nCheck: login is lowercase (/setlogin), key copied in full (64 chars).';
      } else if (m.indexOf('not approved') !== -1) {
        msg = 'Login not confirmed in Telegram. If this wasn\'t you, change your key: /newkey.';
      } else if (m.indexOf('timed out') !== -1) {
        msg = 'Telegram confirmation timed out — try signing in again.';
      } else if (m.indexOf('too many') !== -1) {
        msg = 'Too many attempts. Wait a minute.';
      }
      showErr(msg);
    } finally {
      if (submitBtn) { submitBtn.disabled = false; submitBtn.textContent = prevLabel; }
    }
  }

  /* ---- init ---- */
  async function init() {
    wireButtons();
    if (form) form.addEventListener('submit', handleSubmit);
    var me = await fetchMe();
    if (me) renderAuthed(me);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
