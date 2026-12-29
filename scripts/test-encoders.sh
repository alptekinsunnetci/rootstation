#!/bin/sh
# Connects BUTT, Liquidsoap and ezstream (the library that Mixxx uses) to a
# throw-away engine, with and without TLS, and listens to what comes out.
set -eu
cd "$(dirname "$0")/.."
export MSYS_NO_PATHCONV=1
root=$(pwd -W 2>/dev/null || pwd)
liquidsoap=savonet/liquidsoap:v2.4.2
p=rsbs-encoders
if [ -z "${NO_BUILD:-}" ]; then
	docker build -q --target engine -t rsbs-engine . >/dev/null
	docker build -q --target loadtest -t rsbs-loadtest . >/dev/null
fi
docker build -q -t $p scripts/encoders >/dev/null
clean() { docker rm -f $p-engine $p-test $p-liquidsoap >/dev/null 2>&1 || true; docker volume rm $p-work $p-data >/dev/null 2>&1 || true; docker network rm $p >/dev/null 2>&1 || true; }
clean
trap clean EXIT INT TERM
docker network create $p >/dev/null
docker run --rm rsbs-loadtest -gen-config -sources 1 | docker run --rm -i -v $p-work:/work -v $p-data:/d $p sh -ec '
	cat >/d/stations.json
	cd /work
	openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=Test CA" -keyout /tmp/ca.key -out ca.pem 2>/dev/null
	openssl req -newkey rsa:2048 -nodes -subj "/CN=yayin.test.local" -keyout /d/key.pem -out /tmp/csr.pem 2>/dev/null
	echo "subjectAltName=DNS:yayin.test.local" >/tmp/ext
	openssl x509 -req -in /tmp/csr.pem -CA ca.pem -CAkey /tmp/ca.key -days 2 -extfile /tmp/ext -out /d/cert.pem 2>/dev/null
	ffmpeg -loglevel error -f lavfi -i "sine=440:duration=120" -ac 2 -b:a 128k -metadata title="Şarkı Ğüneş İzmir" -metadata artist="Çağrı" t.mp3
	d=/var/lib/rootstation
	echo "{\"listen\":[\":8000\"],\"internal_listen\":\"127.0.0.1:8010\",\"data_dir\":\"$d\",\"tls\":{\"listen\":[\":443\"],\"cert_file\":\"$d/cert.pem\",\"key_file\":\"$d/key.pem\"}}" >/d/engine.json
	chown -R 10001:10001 /d; chmod 777 /work'
docker run -d --name $p-engine --network $p --network-alias yayin.test.local -v $p-data:/var/lib/rootstation rsbs-engine -config /var/lib/rootstation/engine.json >/dev/null
docker run -d --name $p-test --network $p -v $p-work:/work $p sh /encoders.sh >/dev/null
( # Liquidsoap has an image of its own; the test asks for one case after the other.
	for c in mp3 aac put tls end; do
		until docker exec $p-test test -e /work/next 2>/dev/null; do sleep 0.3; done
		docker rm -f $p-liquidsoap >/dev/null 2>&1 || true
		[ $c != end ] || break
		sleep 1.5
		docker run -d --name $p-liquidsoap --network $p -e CASE=$c -v $p-work:/work:ro -v "$root/scripts/encoders/test.liq:/test.liq:ro" --entrypoint liquidsoap $liquidsoap /test.liq >/dev/null
		docker exec $p-test rm -f /work/next
	done
) &
docker logs -f $p-test
code=$(docker wait $p-test)
[ "$code" = 0 ] && echo "ENCODER TEST: PASS" || { echo "ENCODER TEST: FAIL"; docker logs --tail 20 $p-engine >&2; exit 1; }
