#!/bin/sh
# Installs a new version: unpack it over this folder (or set VERSION in .env
# when you use ready-made images), then run ./update.sh
#
# Everything but the streaming engine is replaced at once; that does not
# interrupt the radio streams, but video stations for some seconds. The new engine starts at the time that you choose in
# the panel under System, because listeners are cut off for a moment then.
# Usage: ./update.sh [now]      now: replace the engine immediately, too
set -eu
cd "$(dirname "$0")"
# Without this every build gets a new image id, and the engine would be replaced for nothing.
export BUILDX_NO_DEFAULT_ATTESTATIONS=1
die() { echo "ERROR: $*" >&2; exit 1; }
[ -f .env ] || die "There is no installation in this folder. Run ./install.sh"
grep -q '^COMPOSE_FILE=docker-compose.edge.yml' .env && die "On an edge server: pause it in the panel, wait until its listeners have left, then run ./install.sh edge"
pid=backups/.update.pid

# The containers run as an unprivileged user, and git or tar may have applied a strict umask.
readable() { [ -z "$(find deploy ! -perm -004)" ] || chmod -R a+rX deploy; }
panel() { docker compose exec -T panel /panel engine-update "$@"; }
engine() {
	readable
	docker compose up -d --no-deps engine
	i=0
	until docker compose exec -T engine /engine -health http://127.0.0.1:8010/healthz >/dev/null 2>&1; do
		i=$((i + 1))
		[ $i -lt 30 ] || die "The new engine did not start. See: docker compose logs engine"
		sleep 1
	done
	panel done || true
	echo "The new engine is running."
}

case ${1:-} in
wait) # runs in the background
	trap 'rm -f "$pid"' EXIT
	while :; do
		case $(panel due 2>/dev/null || true) in
		due) break ;;
		none) exit 0 ;; # install.sh has replaced the engine meanwhile
		esac
		sleep 30
	done
	date
	engine
	exit 0
	;;
'' | now) ;;
*) die "Usage: ./update.sh [now]" ;;
esac

if [ -f $pid ]; then # an older update that still waits
	old=$(cat $pid)
	if tr '\0' ' ' <"/proc/$old/cmdline" 2>/dev/null | grep -q 'update.sh wait'; then kill "$old" 2>/dev/null || true; fi
	rm -f $pid 2>/dev/null || true
fi
readable
if grep -q '^IMAGE_PREFIX=.' .env; then docker compose pull; else docker compose build; fi
docker compose up -d --remove-orphans $(docker compose config --services | grep -vx engine)
i=0
until docker compose exec -T panel /panel health >/dev/null 2>&1; do
	i=$((i + 1))
	[ $i -lt 60 ] || die "The new panel did not start. See: docker compose logs panel"
	sleep 1
done
image=$(docker compose config --images | grep 'engine:')
version=$(docker run --rm --network none "$image" version)
wanted="$(docker image inspect -f '{{.Id}}' "$image") $(docker compose config --hash engine | cut -d' ' -f2)"
if [ "$(docker inspect -f '{{.Image}} {{index .Config.Labels "com.docker.compose.config-hash"}}' "$(docker compose ps -aq engine)")" = "$wanted" ]; then
	panel done
	echo "Everything is up to date. The engine did not change."
elif [ "${1:-}" = now ]; then
	engine
else
	panel offer "$version"
	mkdir -p backups
	nohup sh ./update.sh wait </dev/null >backups/update.log 2>&1 &
	echo $! >$pid
	echo "The panel is up to date. Choose the time for the new engine in the panel under System."
fi
