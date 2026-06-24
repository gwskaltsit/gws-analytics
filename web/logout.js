/* logout.js — shared "account + Logout" header block for internal pages
 * (Accounts/Analytics/Settings). Home renders this itself (home.js).
 *
 * 1) Fills #header-user with the account name if the page didn't set it.
 * 2) Wires logout on #logout-btn → POST /api/auth/logout → Home. */
(function () {
  'use strict';

  var userEl = document.getElementById('header-user');
  var btn = document.getElementById('logout-btn');

  // Account name — only if the page didn't set it itself.
  if (userEl && !userEl.textContent.trim()) {
    fetch('/api/auth/me', { credentials: 'same-origin' })
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (j) {
        var d = j && (j.data || j);
        if (d && d.display) userEl.textContent = d.display + (d.role ? ' (' + d.role + ')' : '');
      })
      .catch(function () {});
  }

  if (btn) {
    btn.addEventListener('click', async function () {
      btn.disabled = true;
      try {
        await fetch('/api/auth/logout', { method: 'POST', credentials: 'same-origin' });
      } catch (_) { /* redirect to Home regardless */ }
      window.location.href = '/';
    });
  }
})();
