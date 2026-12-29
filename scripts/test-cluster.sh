#!/bin/sh
# Adds two edge servers to a freshly installed server on this computer and
# stops them while a browser is listening. The edges have a network of their
# own with fixed addresses; panel and archive are connected to it.
# Usage: SETUP_CODE=... PROJECT=rootstation scripts/test-cluster.sh
set -eu
cd "$(dirname "$0")/.."
export MSYS_NO_PATHCONV=1
root=$(pwd -W 2>/dev/null || pwd)
project=${PROJECT:-rootstation}
net=rsbs-edges prefix=172.31.244
main=$prefix.1 # the engine uses the network of the host
image=${ENGINE_IMAGE:-localhost/rootstation-engine:local}
shots=data/shots
mkdir -p $shots
rm -f $shots/cluster-kill-* $shots/cluster-start-* $shots/cluster-pause-*
services=$(docker ps -q --filter "label=com.docker.compose.project=$project" --filter label=com.docker.compose.service=panel
	docker ps -q --filter "label=com.docker.compose.project=$project" --filter label=com.docker.compose.service=archive5651)
watcher=
clean() {
	[ -z "$watcher" ] || kill "$watcher" 2>/dev/null || true
	docker rm -f rsbs-edge1 rsbs-edge2 >/dev/null 2>&1 || true
	docker volume rm rsbs-edge1 rsbs-edge2 >/dev/null 2>&1 || true
	for c in $services; do docker network disconnect $net "$c" >/dev/null 2>&1 || true; done
	docker network rm $net >/dev/null 2>&1 || true
}
clean
trap clean EXIT INT TERM
docker network create --subnet $prefix.0/24 --gateway $main $net >/dev/null
for c in $services; do docker network connect $net "$c"; done
edges=
for n in 1 2; do
	ip=$prefix.1$n
	docker run -d --name rsbs-edge$n --network "$net" --ip "$ip" --read-only --cap-drop ALL --cap-add NET_BIND_SERVICE \
		-e SERVER_ID=edge$n -e CLUSTER_ADDRESS="$ip:8444" -v rsbs-edge$n:/var/lib/rootstation \
		-v "$root/deploy/edge.json:/etc/rootstation/engine.json:ro" "$image" >/dev/null
done
for n in 1 2; do
	i=0
	until docker exec rsbs-edge$n /engine -health http://127.0.0.1:8010/healthz >/dev/null 2>&1; do
		i=$((i + 1)); [ $i -lt 30 ] || { docker logs rsbs-edge$n; exit 1; }
		sleep 0.5
	done
	edges="$edges${edges:+,}{\"id\":\"edge$n\",\"url\":\"http://$prefix.1$n:8000\",\"code\":\"$(docker exec rsbs-edge$n /engine join-code)\"}"
done
( while :; do
	for f in $shots/cluster-kill-* $shots/cluster-start-* $shots/cluster-pause-*; do
		[ -e "$f" ] || continue
		x=${f##*/cluster-}
		docker "${x%%-*}" "rsbs-${x#*-}" >/dev/null && rm -f "$f"
	done
	sleep 0.1
done ) & watcher=$!
docker run --rm --init --network host --ipc host -e SETUP_CODE="${SETUP_CODE:?}" -e SHOTS=/shots -e EDGES="[$edges]" -e MAIN_ADDRESS="$main:8444" \
	-v "$root/web/e2e:/e2e/t:ro" -v "$root/$shots:/shots" rsbs-e2e npx playwright test -c t cluster
