#!/bin/sh
# Runs all Go checks in containers, independent groups side by side.
# Usage: scripts/test.sh [quick]     "quick" leaves out the ffmpeg playback tests.
set -eu
cd "$(dirname "$0")/.."
export MSYS_NO_PATHCONV=1
root=$(pwd -W 2>/dev/null || pwd) # Git Bash needs the Windows path
net=rsbs-test
docker network inspect $net >/dev/null 2>&1 || docker network create $net >/dev/null
up() { # name alias image options...
	name=$1 alias=$2 image=$3; shift 3
	[ "$(docker inspect -f '{{.State.Running}}' "$name" 2>/dev/null)" = true ] && return
	docker rm -f "$name" >/dev/null 2>&1 || true
	docker run -d --name "$name" --network $net --network-alias "$alias" "$@" "$image" ${cmd:-} >/dev/null
}
cmd="postgres -c max_connections=300" up rsbs-test-pg pg postgres:18-alpine -e POSTGRES_PASSWORD=test --tmpfs /var/lib/postgresql
up rsbs-test-ch ch clickhouse/clickhouse-server:latest -e CLICKHOUSE_PASSWORD=test --tmpfs /var/lib/clickhouse --ulimit nofile=262144:262144
if [ "$(docker inspect -f '{{.State.Running}}' rsbs-dev 2>/dev/null)" != true ]; then
	docker build -q -t rsbs-dev -f deploy/dev.Dockerfile deploy >/dev/null
	cmd="sleep infinity" up rsbs-dev dev rsbs-dev -v "$root:/src" -v rsbs-gocache:/root/.cache/go-build -v rsbs-gomod:/go/pkg/mod
fi
for i in $(seq 60); do
	docker exec rsbs-test-pg pg_isready -q -h 127.0.0.1 2>/dev/null && docker exec rsbs-dev curl -sf http://ch:8123/ping >/dev/null 2>&1 && break
	sleep 1
done

logs=$(mktemp -d)
trap 'rm -rf "$logs"' EXIT
t="docker exec -e RSBS_TEST_DB=postgres://postgres:test@pg/ -e RSBS_TEST_CH=http://default:test@ch:8123/ rsbs-dev"
docker exec rsbs-dev sh -c 'test -z "$(gofmt -l cmd internal web)" || { gofmt -l cmd internal web; exit 1; }; go vet ./...'
$t go test -race -timeout 90s $(docker exec rsbs-dev go list ./... | grep -v '/internal/engine$\|/internal/panel$\|/internal/video$' | tr '\n' ' ') >"$logs/1-units" 2>&1 & p1=$!
$t go test -race -timeout 90s -skip FFmpeg ./internal/engine >"$logs/2-engine" 2>&1 & p2=$!
$t go test -race -timeout 90s ./internal/panel >"$logs/3-panel" 2>&1 & p3=$!
p4= p5=
if [ "${1:-}" != quick ]; then
	$t go test -race -timeout 90s -run '^TestFFmpeg(Renditions|EndToEnd)' ./internal/engine >"$logs/4-ffmpeg" 2>&1 & p4=$!
	$t go test -race -timeout 90s -run FFmpeg -skip '^TestFFmpeg(Renditions|EndToEnd)' ./internal/engine >"$logs/5-ffmpeg" 2>&1 & p5=$!
fi
bad=0
for p in $p1 $p2 $p3 $p4 $p5; do wait $p || bad=1; done
# These encode and play video in real time, so nothing else may run meanwhile.
skip='^$'
[ "${1:-}" != quick ] || skip=FFmpeg
$t go test -race -timeout 150s -skip "$skip" ./internal/video >"$logs/6-video" 2>&1 || bad=1
grep -hv 'no test files' "$logs"/*
[ $bad = 0 ] && echo "ALL PASSED" || { echo "FAILED"; exit 1; }
