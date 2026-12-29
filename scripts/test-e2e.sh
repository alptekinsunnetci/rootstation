#!/bin/sh
# Browser tests against a freshly installed server on this computer (ports 8000 and 8080).
# Usage: SETUP_CODE=... scripts/test-e2e.sh [playwright arguments]
set -eu
cd "$(dirname "$0")/.."
export MSYS_NO_PATHCONV=1
root=$(pwd -W 2>/dev/null || pwd)
docker build -q -t rsbs-e2e web/e2e >/dev/null
mkdir -p data/shots
docker run --rm --init --network host --ipc host -e SETUP_CODE="${SETUP_CODE:?}" -e SHOTS=/shots \
	-v "$root/web/e2e:/e2e/t:ro" -v "$root/data/shots:/shots" rsbs-e2e npx playwright test -c t "$@"
