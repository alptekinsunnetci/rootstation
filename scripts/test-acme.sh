#!/bin/sh
# Orders and renews a certificate from Pebble, Let's Encrypt's test CA, while
# HTTPS listeners stay connected.
set -eu
export MSYS_NO_PATHCONV=1
if [ -z "${NO_BUILD:-}" ]; then
  docker build -q --target engine -t rsbs-engine "$(dirname "$0")/.." >/dev/null
  docker build -q --target loadtest -t rsbs-loadtest "$(dirname "$0")/.." >/dev/null
fi
P=rsbs-acme
cleanup() { docker rm -f $P-ca $P-engine >/dev/null 2>&1 || true; docker volume rm $P-data >/dev/null 2>&1 || true; docker network rm $P >/dev/null 2>&1 || true; }
cleanup
trap cleanup EXIT INT TERM
docker network create $P >/dev/null
docker volume create $P-data >/dev/null
CA_IMAGE=ghcr.io/letsencrypt/pebble:latest
docker create --name $P-ca --network $P --network-alias pebble -e PEBBLE_VA_NOSLEEP=1 $CA_IMAGE -config /cfg.json -dnsserver 127.0.0.11:53 >/dev/null
TMP=$(mktemp -d)
! command -v cygpath >/dev/null || TMP=$(cygpath -m "$TMP") # Git Bash: docker needs the Windows path
docker cp $P-ca:/test/certs/pebble.minica.pem "$TMP/ca.pem"
cat > "$TMP/cfg.json" <<'J'
{"pebble":{"listenAddress":"0.0.0.0:14000","managementListenAddress":"0.0.0.0:15000","certificate":"/test/certs/localhost/cert.pem","privateKey":"/test/certs/localhost/key.pem","httpPort":80,"tlsPort":443,"ocspResponderURL":"","externalAccountBindingRequired":false,"retryAfter":{"authz":1,"order":1}}}
J
docker cp "$TMP/cfg.json" $P-ca:/cfg.json
docker start $P-ca >/dev/null
docker run --rm rsbs-loadtest -gen-config -sources 2 > "$TMP/stations.json"
# The test certificate of Pebble's API is issued for "pebble".
docker run --rm -i -v $P-data:/d alpine sh -c 'cat > /d/ca.pem' < "$TMP/ca.pem"
sed 's/^ "tls": {/ "tls": {/; s/"stream_domain": ""/"stream_domain": "yayin.test.local"/; s/"email": ""/"email": "admin@test.local"/' "$TMP/stations.json" |
  docker run --rm -i -v $P-data:/d alpine sh -c 'cat > /d/stations.json
echo "{\"listen\":[\":8000\"],\"internal_listen\":\"127.0.0.1:8010\",\"internal_socket\":\"/var/lib/rootstation/engine.sock\",\"data_dir\":\"/var/lib/rootstation\",\"tls\":{\"listen\":[\":443\"],\"http_listen\":[\":80\"],\"acme_directory\":\"https://pebble:14000/dir\",\"acme_root_file\":\"/var/lib/rootstation/ca.pem\"}}" > /d/engine.json
chown -R 10001:10001 /d'
docker run -d --name $P-engine --network $P --network-alias yayin.test.local -v $P-data:/var/lib/rootstation rsbs-engine -config /var/lib/rootstation/engine.json >/dev/null
api() { docker run --rm --user 10001 -v $P-data:/d curlimages/curl:8.17.0 -sS --unix-socket /d/engine.sock "$@"; }
certs() { api http://e/v1/certificates; }
serial() { certs | sed -n 's/.*"serial":"\([^"]*\)".*/\1/p'; }
# What a new visitor gets, not only what the engine reports.
served() { docker run --rm --network $P curlimages/curl:8.17.0 -sk -o /dev/null -w '%{certs}' https://yayin.test.local/ | sed -n 's/^Serial Number: *//p' | head -1; }
i=0; while [ -z "$(serial)" ]; do i=$((i+1)); [ $i -lt 25 ] || { echo "no certificate"; docker logs $P-engine | tail -20; docker logs $P-ca | tail -20; exit 1; }; sleep 1; done
S1=$(serial); V1=$(served); echo "issued:  $(certs)"
docker run --rm --init --name $P-load --network $P rsbs-loadtest -addr yayin.test.local:8000 -tls-addr yayin.test.local:443 -tls-name yayin.test.local \
  -metrics "" -sources 2 -listeners 200 -ramp 2s -duration 15s > "$TMP/load.log" 2>&1 & L=$!
sleep 8
api -X POST -w 'renew: HTTP %{http_code}\n' http://e/v1/certificates/yayin.test.local/renew
S2=$(serial); V2=$(served); echo "renewed: $(certs)"
wait $L && ok=1 || ok=0
tail -24 "$TMP/load.log"
[ "$S1" != "$S2" ] || { echo "FAIL: serial did not change"; exit 1; }
[ -n "$V1" ] && [ "$V1" != "$V2" ] || { echo "FAIL: visitors still get the old certificate ($V1, $V2)"; exit 1; }
certs | grep -q '"renew_at"' || { echo "FAIL: no renewal time from ARI"; exit 1; }
[ $ok = 1 ] || { echo "FAIL: listeners were disturbed"; exit 1; }
echo "ACME TEST: PASS"
