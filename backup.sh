#!/bin/sh
# The panel makes encrypted backups by schedule, see docs/operations.md. This
# script is for a backup without the panel, for example before an update.
# Saves settings, accounts, statistics, uploaded files, certificates and the
# 5651 archive to backups/. The stream goes on; the panel stops for a moment.
# Usage: ./backup.sh       Older backups are deleted after BACKUP_DAYS (7) days.
#
# Not in the backup: full IP addresses of the security log, which must not
# outlive their retention time, and secrets/archive_key, which must be kept
# in another place than the archive that it opens.
set -eu
cd "$(dirname "$0")"
export MSYS_NO_PATHCONV=1
umask 077
die() { echo "ERROR: $*" >&2; exit 1; }
[ -f .env ] || die "There is no installation in this folder."
grep -q '^COMPOSE_FILE=docker-compose.edge.yml' .env && die "An edge server holds no data that needs a backup."

name=rootstation-$(date +%Y%m%d-%H%M%S)
dir=backups/$name
mkdir -p "$dir"
stopped= done=
finish() {
	[ -n "$done" ] || echo "ERROR: The backup failed." >&2
	[ -z "$stopped" ] || docker compose start $stopped >/dev/null 2>&1 || echo "WARNING: could not start: $stopped" >&2
	rm -rf "$dir" "backups/$name.tar.gz.tmp"
}
trap finish EXIT
trap 'exit 1' HUP INT TERM # HUP: the SSH connection broke

id() { docker compose ps -aq "$1"; }
pack() { # pack SERVICE PATH...: a tar file with these folders of a container
	s=$1; shift
	docker run --rm --user 0 --network none --volumes-from "$(id "$s"):ro" --entrypoint tar "$(docker inspect -f '{{.Config.Image}}' "$(id media)")" -C / "$@" -cf -
}
clickhouse() { docker compose exec -T clickhouse clickhouse-client --database rootstation --query "$1"; } # user and password come from its environment

running=$(docker compose ps --services --status running)
for s in postgres clickhouse; do
	echo "$running" | grep -qx $s || die "$s is not running."
done
# Nobody writes while the two databases are saved, so they fit together.
# The engine keeps new statistics and 5651 records on its disk meanwhile.
for s in panel archive5651; do
	if echo "$running" | grep -qx $s; then stopped="$stopped $s"; fi
done
[ -z "$stopped" ] || docker compose stop $stopped >/dev/null 2>&1

docker compose exec -T postgres pg_dump -U rootstation rootstation >"$dir/postgres.sql"
grep -q 'PostgreSQL database dump complete' "$dir/postgres.sql" || die "The PostgreSQL dump is incomplete."
mkdir "$dir/clickhouse"
tables=$(clickhouse "SELECT name FROM system.tables WHERE database = currentDatabase() AND name != 'access_log' ORDER BY name") || die "ClickHouse does not answer."
[ -n "$tables" ] || die "The statistics tables are missing."
for t in $tables; do
	clickhouse "SHOW CREATE TABLE $t FORMAT TSVRaw" >"$dir/clickhouse/$t.sql"
	clickhouse "SELECT * FROM $t FORMAT Native" >"$dir/clickhouse/$t.native"
done
pack panel var/lib/rootstation-panel var/lib/rootstation-media >"$dir/files.tar"
# Without the records on their way to the panel, which hold addresses.
engine=var/lib/rootstation
pack engine --exclude $engine/spool --exclude $engine/known.json $engine >"$dir/engine.tar"
if [ -n "$(id backup)" ]; then pack backup var/lib/rootstation-backup >"$dir/backup.tar"; fi
if [ -n "$(docker compose --profile law5651 ps -aq archive5651 2>/dev/null)" ]; then
	pack archive5651 var/lib/rootstation-archive >"$dir/archive.tar"
fi
cp .env "$dir/env"
cp deploy/engine.json deploy/tsa-ca.pem "$dir/" # you may have changed them
tar -czf "backups/$name.tar.gz.tmp" -C backups "$name"
mv "backups/$name.tar.gz.tmp" "backups/$name.tar.gz"
done=1
find backups -maxdepth 1 -name 'rootstation-*.tar.gz' -mtime "+$((${BACKUP_DAYS:-7} - 1))" -exec rm -f {} +
echo "Saved: backups/$name.tar.gz"
echo "It contains passwords and keys. Store a copy on another computer."
if [ -f "$dir/archive.tar" ]; then echo "secrets/archive_key is not in it: keep that file in a separate safe place."; fi
