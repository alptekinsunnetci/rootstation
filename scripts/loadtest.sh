#!/bin/sh
# Runs the load test against a throw-away engine container on this host.
# Usage: scripts/loadtest.sh [loadtest flags], e.g. -sources 200 -listeners 10000 -duration 1h
set -eu
root=$(cd "$(dirname "$0")/.." && { pwd -W 2>/dev/null || pwd; }) # Git Bash needs the Windows path
export MSYS_NO_PATHCONV=1
if [ -z "${NO_BUILD:-}" ]; then
  docker build -q --target engine -t rsbs-engine "$root" >/dev/null
  docker build -q --target loadtest -t rsbs-loadtest "$root" >/dev/null
fi
NAME=rsbs-loadtest-engine
PORT=${PORT:-18000}
METRICS=${METRICS:-18010}
VOL=rsbs-loadtest-data
cleanup() { docker rm -f "$NAME" >/dev/null 2>&1 || true; docker volume rm "$VOL" >/dev/null 2>&1 || true; }
cleanup
trap cleanup EXIT INT TERM
docker volume create "$VOL" >/dev/null
docker run --rm rsbs-loadtest -gen-config "$@" |
  docker run --rm -i -v "$VOL:/d" alpine sh -c "cat > /d/stations.json &&
    echo '{\"server_id\":\"loadtest\",\"listen\":[\"127.0.0.1:$PORT\"],\"internal_listen\":\"127.0.0.1:$METRICS\",\"data_dir\":\"/var/lib/rootstation\"}' > /d/engine.json &&
    chown -R 10001:10001 /d"
docker run -d --name "$NAME" --network host --ulimit nofile=200000:200000 -v "$VOL:/var/lib/rootstation" \
  rsbs-engine -config /var/lib/rootstation/engine.json >/dev/null
i=0
until docker exec "$NAME" /engine -health "http://127.0.0.1:$METRICS/healthz" >/dev/null 2>&1; do
  i=$((i + 1))
  [ $i -lt 20 ] || { docker logs --tail 5 "$NAME" >&2; echo "ERROR: the engine did not start" >&2; exit 1; }
  sleep 0.5
done
docker run --rm --init --network host --ulimit nofile=200000:200000 rsbs-loadtest \
  -addr "127.0.0.1:$PORT" -metrics "http://127.0.0.1:$METRICS/metrics" "$@"
