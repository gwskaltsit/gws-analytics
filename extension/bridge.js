// GWS Helper — site ↔ extension bridge. Injected ONLY on the GWS server origin
// (registered dynamically in the background after the host permission is granted).
//
// Protocol (CustomEvent on window):
//   site   → 'gws-helper-ping'                            → bridge replies 'gws-helper-pong'
//   site   → 'gws-helper-sync' {platform, steam_id}       → background.doSync(platform, steam_id)
//   bridge → 'gws-helper-sync-result' {platform, ok, message|error}
(() => {
  const api = typeof browser !== 'undefined' ? browser : chrome;

  // Firefox Xray: detail from a content script is visible to the page only via cloneInto.
  function emit(name, detail) {
    const d = typeof cloneInto === 'function' ? cloneInto(detail, window) : detail;
    window.dispatchEvent(new CustomEvent(name, { detail: d }));
  }

  window.addEventListener('gws-helper-ping', () => emit('gws-helper-pong', {}));

  window.addEventListener('gws-helper-sync', (ev) => {
    const d = (ev && ev.detail) || {};
    const platform = String(d.platform || '');
    // Instance identity anchors from the card: pass both, the extension checks the relevant one.
    const expect = { steam_id: String(d.steam_id || ''), platform_user_id: String(d.platform_user_id || '') };
    Promise.resolve(api.runtime.sendMessage({ type: 'site-sync', platform, expect }))
      .then((res) => emit('gws-helper-sync-result', Object.assign({ platform }, res || { ok: false, error: 'no response from extension' })))
      .catch((e) => emit('gws-helper-sync-result', { platform, ok: false, error: String((e && e.message) || e) }));
  });

  emit('gws-helper-pong', {}); // announce: bridge is on the page
})();
