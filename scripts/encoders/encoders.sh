# Runs inside the container: connects each encoder and listens to it.
set -u
export LANG=C.UTF-8 DISPLAY=:9 HOME=/root PULSE_SINK=n PULSE_SOURCE=n.monitor
cd /tmp
cp /work/ca.pem /usr/local/share/ca-certificates/test.crt && update-ca-certificates >/dev/null 2>&1
title="Çağrı - Şarkı Ğüneş İzmir"
base=http://yayin.test.local:8000/test0000
bad=0
check() { # check NAME CODEC
	i=0
	until curl -s $base/nowplaying.json | tee now.json | grep -q "\"live\":true,\"playing\":true,\"title\":\"$title\",\"codec\":\"$2\""; do
		i=$((i + 1))
		[ $i -lt 24 ] || { echo "FAIL  $1: $(cat now.json)"; bad=1; return; }
		sleep 0.5
	done
	timeout 4 curl -s $base/live -o got
	seconds=$(ffmpeg -hide_banner -i got -f null - 2>&1 | sed -n 's/.*time=00:00:0\([0-9.]*\).*/\1/p' | tail -1)
	case $seconds in [4-9]*) echo "ok    $1: $2, title, ${seconds}s of audio in 4s" ;; *) echo "FAIL  $1: audio cannot be played"; bad=1 ;; esac
}
gone() { sleep 1.5; }

ez() { # ez NAME PORT TLS MOUNT
	cat >ez.xml <<X
<?xml version="1.0" encoding="UTF-8"?>
<ezstream><servers><server><protocol>HTTP</protocol><hostname>yayin.test.local</hostname><port>$2</port><user>source</user><password>loadtest</password><tls>$3</tls><ca_file>/etc/ssl/certs/ca-certificates.crt</ca_file></server></servers>
<streams><stream><mountpoint>$4</mountpoint><format>MP3</format></stream></streams>
<intakes><intake><type>file</type><filename>/work/t.mp3</filename></intake></intakes></ezstream>
X
	chmod 600 ez.xml
	ezstream -c ez.xml >ez.log 2>&1 & p=$!
	check "$1" mp3
	kill $p; wait $p 2>/dev/null; gone
}
ez "libshout (ezstream)" 8000 none /test0000/live
ez "libshout, one-part mount" 8000 none /test0000_live
ez "libshout, TLS" 443 required /test0000/live
ez "libshout, TLS found by itself" 443 may /test0000/live

ffmpeg -loglevel error -re -i /work/t.mp3 -c:a libmp3lame -b:a 128k -content_type audio/mpeg -f mp3 -tls 1 icecast://source:loadtest@yayin.test.local:443/test0000/live & p=$!
sleep 1.5; curl -sS -o /dev/null -u source:loadtest -G https://yayin.test.local/admin/metadata -d mode=updinfo -d mount=/test0000/live --data-urlencode "song=$title"
check "ffmpeg, TLS" mp3
kill $p; wait $p 2>/dev/null; gone

(Xvfb :9 -screen 0 1280x900x24 >/dev/null 2>&1 &)
pulseaudio --start --exit-idle-time=-1 >/dev/null 2>&1; sleep 1
pactl load-module module-null-sink sink_name=n >/dev/null
pactl set-default-source n.monitor
(ffmpeg -loglevel error -re -stream_loop -1 -i /work/t.mp3 -f pulse -device n music >/dev/null 2>&1 &)
timeout 5 butt -c butt.cfg >/dev/null 2>&1 # writes the default settings
butt_() { # butt_ NAME PORT TLS
	sed -e 's/^server =.*/server = r/; s/^num_of_srv = 0/num_of_srv = 1/; s/^srv_ent =.*/srv_ent = r/; s/^check_for_update = 1/check_for_update = 0/' butt.cfg >b.cfg
	printf '\n[r]\naddress = yayin.test.local\nport = %s\npassword = loadtest\ntype = 1\ntls = %s\ncert_hash = \nmount = test0000/live\nusr = source\n' "$2" "$3" >>b.cfg
	butt -c b.cfg -p 1300 >butt.log 2>&1 & p=$!
	sleep 3; butt -p 1300 -s r >/dev/null 2>&1; sleep 1.5; butt -p 1300 -u "$title" >/dev/null 2>&1
	check "$1" mp3
	kill -9 $p; wait $p 2>/dev/null; gone
}
butt_ "BUTT" 8000 0
butt_ "BUTT, TLS" 443 1

for x in "Liquidsoap, MP3:mp3" "Liquidsoap, AAC:aac" "Liquidsoap, PUT:mp3" "Liquidsoap, TLS:mp3"; do
	touch "/work/next"; while [ -e /work/next ]; do sleep 0.2; done # the host starts the next one
	check "${x%:*}" "${x#*:}"
done
touch /work/next
exit $bad
