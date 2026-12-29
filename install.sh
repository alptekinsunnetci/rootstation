#!/bin/sh
# Installs rootStation Broadcast Server with Docker Compose.
# Asks for the domains, or takes them from the environment:
#   STREAM_DOMAIN=yayin.example.com PANEL_DOMAIN=panel.example.com ACME_EMAIL=... TURKISH_HOST=1 ./install.sh -y
# An additional server for listeners, see docs/cluster.md:
#   SERVER_ID=edge1 CLUSTER_ADDRESS=edge1.example.com:8444 ./install.sh edge -y
# With IMAGE_PREFIX and VERSION it downloads ready-made images, see docs/install.md.
# Running it again keeps all existing values and updates the containers.
set -eu
cd "$(dirname "$0")"
# Without this every build gets a new image id, and the engine would be replaced for nothing.
export BUILDX_NO_DEFAULT_ATTESTATIONS=1
umask 077

say() { printf '%s\n' "$*"; }
die() { say "ERROR: $*" >&2; exit 1; }
yes= edge=
for a; do
	case $a in
	-y) yes=1 ;;
	edge) edge=1 ;;
	*) die "Unknown argument $a. Usage: ./install.sh [edge] [-y]" ;;
	esac
done

command -v docker >/dev/null || die "Docker is not installed. See https://docs.docker.com/engine/install/"
docker compose version >/dev/null 2>&1 || die "The Docker Compose plugin is missing."
docker info >/dev/null 2>&1 || die "Docker does not answer. Start it, or run this script as root."

random() { od -An -N "$1" -tx1 /dev/urandom | tr -d ' \n'; }
value() { # value NAME: the setting in .env, if there is one
	[ -f .env ] && sed -n "s/^$1=//p" .env | tail -1 || true
}
ask() { # ask NAME QUESTION
	eval "v=\${$1:-}"
	if [ -z "$v" ] && [ -z "$yes" ] && [ -t 0 ]; then
		printf '%s: ' "$2"
		read -r v
	fi
	case $v in *[!A-Za-z0-9.@_+:-]*) die "$1 contains characters that are not allowed" ;; esac
	eval "$1=\$v"
}

images() { # lines for .env that select ready-made images, if they are wanted
	[ -n "${IMAGE_PREFIX:-}" ] || return 0
	case $IMAGE_PREFIX${VERSION:-} in *[!A-Za-z0-9._/:-]*) die "IMAGE_PREFIX or VERSION contains characters that are not allowed" ;; esac
	[ -n "${VERSION:-}" ] || die "IMAGE_PREFIX needs a VERSION, e.g. VERSION=1.0.0"
	printf 'IMAGE_PREFIX=%s\nVERSION=%s\n' "$IMAGE_PREFIX" "$VERSION"
}

start() {
	if [ -n "$(value IMAGE_PREFIX)" ]; then
		docker compose pull
	else
		docker compose build
	fi
	docker compose up -d --remove-orphans
}

if [ -n "$edge" ]; then
	if [ ! -f .env ]; then
		ask SERVER_ID "Short name of this server, different on every server, e.g. edge1"
		case $SERVER_ID in
		'' | -* | *[!a-z0-9-]*) die "SERVER_ID must consist of a-z, 0-9 and - and must not begin with -" ;;
		srv1) die "srv1 is the usual name of the main server, choose another SERVER_ID" ;;
		admin | api | player | assets | healthz | metrics) die "$SERVER_ID is a reserved word, choose another SERVER_ID" ;;
		esac
		[ ${#SERVER_ID} -le 63 ] || die "SERVER_ID must not be longer than 63 characters"
		ask CLUSTER_ADDRESS "Address and port at which the main server reaches this one, e.g. edge1.example.com:8444"
		case $CLUSTER_ADDRESS in ?*:8444) ;; *) die "CLUSTER_ADDRESS must end in :8444" ;; esac
		lines=$(images)
		cat >.env <<END
# Written by install.sh for an edge server.
COMPOSE_FILE=docker-compose.edge.yml
SERVER_ID=$SERVER_ID
CLUSTER_ADDRESS=$CLUSTER_ADDRESS
$lines
END
	elif [ "$(value COMPOSE_FILE)" != docker-compose.edge.yml ]; then
		die "This folder already holds the settings of a main server (.env)."
	fi
	chmod 755 deploy && chmod 644 deploy/edge.json
	start
	i=0
	until docker compose exec -T engine /engine -health http://127.0.0.1:8010/healthz >/dev/null 2>&1; do
		i=$((i + 1))
		if [ $i -ge 30 ]; then
			docker compose logs --tail 5 engine >&2
			die "The engine did not start."
		fi
		sleep 1
	done
	say ""
	say "Ready. Open port 8444 for the main server only, and 80, 443 and 8000 for everyone."
	say "Then add this server in the panel under Servers with this join code:"
	say ""
	docker compose exec -T engine /engine join-code
	say ""
	say "The code contains a password. Anyone who has it can control this server."
	exit 0
fi
[ "$(value COMPOSE_FILE)" != docker-compose.edge.yml ] || die "This folder holds an edge server. Run: ./install.sh edge"

if [ ! -f .env ]; then
	# New passwords would lock the panel out of the databases of an existing installation.
	project=${COMPOSE_PROJECT_NAME:-rootstation}
	if [ -n "$(docker volume ls -q --filter "label=com.docker.compose.project=$project")" ]; then
		folder=$(docker ps -a --filter "label=com.docker.compose.project=$project" --format '{{.Label "com.docker.compose.project.working_dir"}}' | head -1)
		die "This computer already has an installation named $project${folder:+ in $folder}, but this folder has no .env. To update it, unpack the new version over that folder and run ./update.sh there. If .env is lost, use the one from a backup."
	fi
	say "Leave the domains empty to try the server without HTTPS."
	ask STREAM_DOMAIN "Domain for the streams, e.g. yayin.example.com"
	ask PANEL_DOMAIN "Domain for the panel, e.g. panel.example.com"
	ask ACME_EMAIL "E-mail address for Let's Encrypt"
	if [ -z "${TURKISH_HOST:-}" ] && [ -z "$yes" ] && [ -t 0 ]; then
		printf 'Do you provide hosting services in Turkey (law no. 5651)? [y/N]: '
		read -r a
		case $a in [yYeE]*) TURKISH_HOST=1 ;; esac
	fi
	lines=$(images)
	cat >.env.tmp <<END
# Written by install.sh. Contains passwords: keep it private and back it up.
STREAM_DOMAIN=$STREAM_DOMAIN
PANEL_DOMAIN=$PANEL_DOMAIN
ACME_EMAIL=$ACME_EMAIL
SERVER_ID=${SERVER_ID:-srv1}
SETUP_CODE=$(random 6)
POSTGRES_PASSWORD=$(random 24)
CLICKHOUSE_PASSWORD=$(random 24)
ARCHIVE_TOKEN=$(random 24)
PANEL_BIND=${PANEL_BIND:-127.0.0.1:8080}
$lines
END
	if [ -n "${TURKISH_HOST:-}" ]; then
		say "COMPOSE_PROFILES=law5651" >>.env.tmp
		say "ARCHIVE_URL=http://archive5651:8095" >>.env.tmp
	fi
	mv .env.tmp .env
fi

if [ ! -f secrets/archive_key ]; then
	mkdir -p secrets
	random 32 >secrets/archive_key.tmp
	# The directory is closed to other users; the container's user must read the file.
	chmod 444 secrets/archive_key.tmp
	mv secrets/archive_key.tmp secrets/archive_key
fi
# The containers run as an unprivileged user.
chmod 755 deploy && chmod 644 deploy/engine.json deploy/clickhouse.xml deploy/tsa-ca.pem

start

say "Waiting for the panel ..."
i=0
until docker compose exec -T panel /panel health >/dev/null 2>&1; do
	i=$((i + 1))
	restarts=$(docker inspect -f '{{.RestartCount}}' "$(docker compose ps -aq panel)" 2>/dev/null || echo 0)
	if [ $i -ge 60 ] || [ "${restarts:-0}" -ge 3 ]; then
		docker compose logs --tail 5 panel >&2
		die "The panel did not start."
	fi
	sleep 1
done

docker compose exec -T panel /panel engine-update done || true # the engine is new, too

domain=$(value PANEL_DOMAIN)
say ""
say "Ready."
if [ -n "$domain" ]; then
	say "  Panel:      https://$domain   (the certificate can take a minute)"
else
	say "  Panel:      http://$(value PANEL_BIND)"
fi
say "  Setup code: $(value SETUP_CODE)   (for the first administrator only)"
if [ -n "$(value ARCHIVE_URL)" ]; then
	say ""
	say "IMPORTANT: copy secrets/archive_key to a safe place. Without it the 5651 archive cannot be read."
fi
