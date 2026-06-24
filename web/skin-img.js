/* skin-img.js — skin icons for tables (Recent Trades / Purchases / Sales, etc.).
 *
 * Source: /assets/skins-images.json  { "Weapon | Paint": { i: <url>, r: <rarity> } }
 * Keys have no wear and no prefixes (★ / StatTrak™ / Souvenir) — we normalize the name on lookup.
 * Cached in localStorage.
 *
 * API (window.SkinImg):
 *   url(name)      → image URL, or '' if not found / map not ready yet
 *   iconHtml(name) → ready <img class="skin-ico"> (or placeholder); insert into innerHTML
 *   hydrate()      → fill src on icons rendered before the map loaded (cold cache)
 */
window.SkinImg = (function () {
  'use strict';
  var KEY = 'gws_skins_img_v2';
  var MAP = null;

  function norm(n) {
    return String(n || '')
      .replace(/^★\s*/, '').replace(/^StatTrak™\s*/, '').replace(/^Souvenir\s*/, '')
      .replace(/\s*\((Factory New|Minimal Wear|Field-Tested|Well-Worn|Battle-Scarred)\)\s*$/, '')
      .trim();
  }
  function esc(s) {
    return String(s).replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
  }

  // Warm cache — synchronously, so the first render already has src.
  try { var c = localStorage.getItem(KEY); if (c) MAP = JSON.parse(c); } catch (e) {}

  function url(name) {
    if (!MAP) return '';
    var e = MAP[norm(name)];
    return (e && e.i) ? e.i : '';
  }

  function iconHtml(name) {
    var u = url(name);
    if (u) return '<img class="skin-ico" src="' + esc(u) + '" alt="" loading="lazy">';
    if (MAP) return '<span class="skin-ico skin-ico--none" aria-hidden="true"></span>'; // map loaded, no image
    return '<img class="skin-ico" data-skin="' + esc(norm(name)) + '" alt="" loading="lazy">'; // hydrate later
  }

  function hydrate() {
    if (!MAP) return;
    document.querySelectorAll('img.skin-ico[data-skin]').forEach(function (img) {
      var e = MAP[img.getAttribute('data-skin')];
      if (e && e.i) img.src = e.i;
      img.removeAttribute('data-skin');
    });
  }

  // Async refresh: cold cache or dictionary update.
  fetch('/assets/skins-images.json', { credentials: 'same-origin' })
    .then(function (r) { return r.ok ? r.json() : null; })
    .then(function (m) {
      if (!m) return;
      MAP = m;
      try { localStorage.setItem(KEY, JSON.stringify(m)); } catch (e) {}
      hydrate();
    })
    .catch(function () {});

  /* --- Hover preview: one shared node, event delegation, rAF positioning --- */
  function initPreview() {
    var box = document.createElement('div');
    box.className = 'skin-preview';
    box.setAttribute('aria-hidden', 'true');
    var img = document.createElement('img');
    box.appendChild(img);
    document.body.appendChild(box);

    var visible = false, mx = 0, my = 0, raf = 0;

    function place() {
      raf = 0;
      var pad = 16, w = box.offsetWidth, h = box.offsetHeight;
      var x = mx + pad, y = my + pad;
      if (x + w > window.innerWidth) x = mx - w - pad;
      if (y + h > window.innerHeight) y = window.innerHeight - h - 4;
      if (y < 4) y = 4;
      box.style.transform = 'translate(' + x + 'px,' + y + 'px)';
    }
    function show(u) {
      if (img.src !== u) img.src = u; // only swap when the skin changes
      box.classList.add('skin-preview--on');
      visible = true;
      if (!raf) raf = requestAnimationFrame(place);
    }
    function hide() {
      box.classList.remove('skin-preview--on');
      visible = false;
    }

    // Preview only when hovering the skin icon itself (.skin-ico), not the name.
    document.addEventListener('mouseover', function (e) {
      var ico = e.target.closest && e.target.closest('.skin-ico');
      if (!ico) return;
      var cell = ico.closest('.skin-cell[data-skin-name]');
      if (!cell) return;
      var u = url(cell.getAttribute('data-skin-name'));
      if (u) show(u);
    });
    document.addEventListener('mouseout', function (e) {
      var ico = e.target.closest && e.target.closest('.skin-ico');
      if (!ico) return;
      var to = e.relatedTarget;
      if (to && to.closest && to.closest('.skin-ico') === ico) return; // movement within the icon
      hide();
    });
    document.addEventListener('mousemove', function (e) {
      if (!visible) return;
      mx = e.clientX; my = e.clientY;
      if (!raf) raf = requestAnimationFrame(place);
    });
    window.addEventListener('scroll', hide, true);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', initPreview);
  } else {
    initPreview();
  }

  return { url: url, iconHtml: iconHtml, hydrate: hydrate, normalize: norm };
})();
