#!/bin/sh
# Runs the end-to-end suite against a fresh Compose stack (data is wiped).
set -eu
cd "$(dirname "$0")"
export E2E_SETUP_TOKEN="${E2E_SETUP_TOKEN:-e2e-setup-token}"
(cd ../deploy/compose && docker compose down -v >/dev/null 2>&1 || true && GUILD_SETUP_TOKEN="$E2E_SETUP_TOKEN" ./guild up)
npx playwright test "$@"
