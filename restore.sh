#!/bin/sh
# Restores a backup of the panel (.tar.gz.age) or of backup.sh (.tar.gz) into
# a new, empty installation.
# Unpack the same version of the software, then run: ./restore.sh FILE
# It asks for the passphrase, or takes it from BACKUP_PASSPHRASE.
set -eu
export MSYS_NO_PATHCONV=1
umask 077
die() { echo "ERROR: $*" >&2; exit 1; }
[ -f "${1:-}" ] || die "Usage: ./restore.sh rootstation-....tar.gz.age"
file=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
cd "$(dirname "$0")"
[ ! -f .env ] || die "This folder already holds an installation (.env). Restore into a freshly unpacked folder."
tmp=$(mktemp -d ./restore.XXXXXX)
begun=
finish() {
	stty echo 2>/dev/null || true
	if [ -n "$begun" ]; then
		[ ! -s "$tmp/log" ] || tail -20 "$tmp/log" >&2
		echo "ERROR: The restore is not complete. Your backup file is unchanged. Before you try again, remove what was restored:" >&2
		echo "  docker compose --profile law5651 down --volumes && rm .env" >&2
	fi
	rm -rf "$tmp"
}
trap finish EXIT
trap 'exit 1' HUP INT TERM # HUP: the SSH connection broke
case $file in
*.age)
	if [ -z "${BACKUP_PASSPHRASE:-}" ]; then
		[ -t 0 ] || die "Set BACKUP_PASSPHRASE or run this in a terminal."
		printf 'Passphrase of the backup: '
		stty -echo
		IFS= read -r BACKUP_PASSPHRASE
		stty echo
		echo
	fi
	export BACKUP_PASSPHRASE
	# A new installation has no .env yet: Compose only wants to see some value here.
	backup() { POSTGRES_PASSWORD=x CLICKHOUSE_PASSWORD=x docker compose "$@"; }
	echo "Preparing the program that opens the backup ..."
	if [ -n "${IMAGE_PREFIX:-}" ]; then backup pull -q backup; else backup build -q backup >/dev/null; fi
	image=$(backup config --images backup | grep 'backup:' | head -1)
	docker run --rm -i --network none --read-only -e BACKUP_PASSPHRASE "$image" decrypt <"$file" >"$tmp/plain.tar.gz" || die "The backup cannot be opened."
	unset BACKUP_PASSPHRASE
	tar -xzf "$tmp/plain.tar.gz" -C "$tmp" --strip-components 1
	rm "$tmp/plain.tar.gz"
	;;
*) tar -xzf "$file" -C "$tmp" --strip-components 1 ;;
esac
[ -f "$tmp/env" ] && [ -f "$tmp/postgres.sql" ] || die "This is not a backup of this software."
if [ -f "$tmp/archive.tar" ] && [ ! -f secrets/archive_key ]; then
	die "This backup contains a 5651 archive. First copy its key to secrets/archive_key."
fi
project=${COMPOSE_PROJECT_NAME:-rootstation}
[ -z "$(docker volume ls -q --filter "label=com.docker.compose.project=$project")" ] || die "Docker volumes of an installation named $project exist on this computer. Remove them first if they are not needed any more."

begun=1
mv "$tmp/env" .env
for f in engine.json tsa-ca.pem; do [ ! -f "$tmp/$f" ] || cat "$tmp/$f" >deploy/$f; done
[ -f secrets/archive_key ] || { mkdir -p secrets; od -An -N 32 -tx1 /dev/urandom | tr -d ' \n' >secrets/archive_key; }
chmod 444 secrets/archive_key
chmod 755 deploy && chmod 644 deploy/engine.json deploy/clickhouse.xml deploy/tsa-ca.pem
if grep -q '^IMAGE_PREFIX=.' .env; then docker compose pull -q; else docker compose build; fi
docker compose create >"$tmp/log" 2>&1
rm "$tmp/log"
id() { docker compose ps -aq "$1"; }
unpack() { # unpack SERVICE: files from stdin go to the volumes of this container
	docker run -i --rm --user 0 --network none --volumes-from "$(id "$1")" --entrypoint tar "$(docker inspect -f '{{.Config.Image}}' "$(id media)")" -xf - -C /
}
unpack panel <"$tmp/files.tar"
unpack engine <"$tmp/engine.tar"
[ ! -f "$tmp/backup.tar" ] || unpack backup <"$tmp/backup.tar"
[ ! -f "$tmp/archive.tar" ] || unpack archive5651 <"$tmp/archive.tar"

docker compose up -d postgres clickhouse >"$tmp/log" 2>&1
rm "$tmp/log"
# User and password come from its environment. The sessions have one partition
# for each day, and ClickHouse normally refuses more than 100 at once.
clickhouse() { docker compose exec -T clickhouse clickhouse-client --database rootstation --max_partitions_per_insert_block 0 --query "$1"; }
i=0
until docker compose exec -T postgres pg_isready -q -h 127.0.0.1 -U rootstation && clickhouse "SELECT 1" </dev/null >/dev/null 2>&1; do
	i=$((i + 1))
	[ $i -lt 60 ] || die "The databases did not start."
	sleep 1
done
docker compose exec -T postgres psql -q -U rootstation -v ON_ERROR_STOP=1 -1 rootstation <"$tmp/postgres.sql" >/dev/null
for f in "$tmp"/clickhouse/*.sql; do
	t=$(basename "$f" .sql)
	clickhouse "$(cat "$f")" </dev/null
	[ ! -s "$tmp/clickhouse/$t.native" ] || clickhouse "INSERT INTO $t FORMAT Native" <"$tmp/clickhouse/$t.native"
done
begun=
echo "Data restored. Starting ..."
sh ./install.sh -y
