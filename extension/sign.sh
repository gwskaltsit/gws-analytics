#!/usr/bin/env bash
# Build + sign GWS Helper as an unlisted (self-distribution) Firefox add-on.
#
# One-time setup:
#   1. Firefox account → https://addons.mozilla.org/developers/addon/api/key/
#      → generate a JWT issuer + secret.
#   2. export AMO_JWT_ISSUER="user:NNNNNN:NNN"
#      export AMO_JWT_SECRET="..."
#
# Run:    ./sign.sh
# Result: ./web-ext-artifacts/gws_helper-<version>.xpi  (signed)
#
# Then: upload the .xpi to the GitHub release v<version> of the Ledevia/gws-helper-dist repo
# and update updates.json (version + update_link) on main of that same repo.
set -euo pipefail
cd "$(dirname "$0")"

: "${AMO_JWT_ISSUER:?set AMO_JWT_ISSUER (see the script header)}"
: "${AMO_JWT_SECRET:?set AMO_JWT_SECRET}"

VERSION=$(node -p "require('./manifest.json').version")
echo "Signing GWS Helper v${VERSION} (unlisted)…"

npx --yes web-ext@latest sign \
  --channel=unlisted \
  --api-key="$AMO_JWT_ISSUER" \
  --api-secret="$AMO_JWT_SECRET" \
  --source-dir=. \
  --ignore-files=sign.sh updates.json *.bak manifest.json.vpnip-bak web-ext-artifacts chrome-build build-chrome.sh \
  --artifacts-dir=./web-ext-artifacts

echo
echo "✓ Signed. File in ./web-ext-artifacts/"
echo "  Publish (manually):"
echo "    cp web-ext-artifacts/<signed>.xpi web-ext-artifacts/gws_helper-${VERSION}.xpi"
echo "    cp web-ext-artifacts/<signed>.xpi web-ext-artifacts/gws_helper-latest.xpi   # stable name for the helper.html install link"
echo "    gh release create v${VERSION} gws_helper-${VERSION}.xpi gws_helper-latest.xpi --repo GWSAnyone/gws-helper-dist --title v${VERSION}"
echo "    # update updates.json (version+update_link → v${VERSION}) via gh api PUT"
echo "  IMPORTANT: always re-upload gws_helper-latest.xpi (--clobber), or releases/latest/download/ breaks."
