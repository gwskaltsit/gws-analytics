#!/usr/bin/env bash
# Builds the Chrome variant of the extension into extension/chrome-build/ for Load unpacked (dev).
# Difference from Firefox: background.service_worker instead of scripts, no gecko block.
# The code (background/bridge/popup) is shared and cross-browser (chrome.* alias).
#
# Run:   ./build-chrome.sh
# Then:  chrome://extensions → Developer mode → Load unpacked → pick extension/chrome-build
set -euo pipefail
cd "$(dirname "$0")"

OUT="chrome-build"
rm -rf "$OUT"
mkdir -p "$OUT"

# Runtime files (shared with Firefox)
cp background.js bridge.js popup.js popup.html "$OUT/"

# Chrome manifest: start from the main one, drop gecko, background → service_worker.
OUT="$OUT" node -e '
  const fs = require("fs");
  const m = require("./manifest.json");
  delete m.browser_specific_settings;          // Firefox-only (id, update_url)
  m.background = { service_worker: "background.js" }; // Chrome MV3 requires an SW
  fs.writeFileSync(process.env.OUT + "/manifest.json", JSON.stringify(m, null, 2) + "\n");
'

VERSION=$(node -p "require('./manifest.json').version")
echo "✓ Chrome build ready: extension/$OUT/ (v$VERSION)"
echo "  Chrome → chrome://extensions → enable Developer mode → Load unpacked → pick the extension/$OUT folder"
echo "  Changed the code → re-run ./build-chrome.sh and click Reload on the extension card."
