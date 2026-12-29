# Video stations

When you add a station you choose **Radio** or **Video**. A video station takes a picture with sound from OBS
Studio or another encoder and shows it on its public page, in your web site or in apps. The kind of a station
cannot be changed later.

Video has its own service. If it fails or is updated, the radio streams go on.

## Encoder

The page **Connection** of the station has all values with a button to copy them. In OBS Studio open
**Settings → Stream**:

| Setting | Value |
|---|---|
| Service | Custom… |
| Server | `rtmps://stream.example.com:443/live` |
| Stream key | The key that is shown when you add the station, or a new one from the page of the station |

And under **Settings → Output**, output mode *Advanced*:

| Setting | Value |
|---|---|
| Video encoder | H.264 (x264, NVENC, Quick Sync or AMF) |
| Audio encoder | AAC |
| Rate control | CBR |
| Bit rate | At most the limit of the station, 8,000 kbps for a new one, sound included |
| Keyframe interval | **2 s**. With 0 (automatic) viewers are much further behind. |

`rtmps://` is encrypted and uses the port of HTTPS, so no other port is needed. An encoder that can only do
RTMP without encryption uses `rtmp://stream.example.com:1935/live`; open port 1935 for it. The key can then be
read on the way. The port is open only while there is a video station.

HEVC, AV1 and other sound formats are refused, because many browsers do not play them. The page of the station
shows why an encoder was refused or cut off.

If a second encoder connects with the right key, it replaces the first one. When the encoder drops out, viewers
see the last picture and go on by themselves when it is back within 30 seconds.

## Viewers

| Address | What |
|---|---|
| `https://stream.example.com/tv1` | Public page, if it is switched on |
| `https://stream.example.com/tv1/player` | Player for an `<iframe>`; the page of the station has the code |
| `https://stream.example.com/tv1/live.m3u8` | HLS for apps and players such as VLC |

The stream is not converted: everyone gets the picture that the encoder sends.

With **low latency** in the settings of the station, viewers are about 2 to 4 seconds behind, without it 4 to 10.
In our test, with Chrome on the same network and a keyframe every 2 seconds, it was 1.7 and 3.7 seconds. Phones and
slow lines need more.

The player starts without sound when the browser does not allow sound before a click. Add `?autoplay=0` to the
address of the player if it should wait for a click.

## How many viewers

Video needs far more bandwidth than radio. By calculation:

| Bit rate | One viewer, one hour | 100 viewers | 1 Gbps line, at most |
|---|---|---|---|
| 1.5 Mbps (480p) | 0.7 GB | 150 Mbps | 660 |
| 3 Mbps (720p) | 1.4 GB | 300 Mbps | 330 |
| 6 Mbps (1080p) | 2.7 GB | 600 Mbps | 160 |

Radio shares the line. Therefore **Settings → Limits** has the highest traffic of video, 500 Mbps for a new
installation. Above it no new viewers are let in; those who watch stay. There is also a limit for the number of
viewers of the server and of each station.

## Statistics, records and limits

Viewers appear in the same statistics, reports, access log and [5651 archive](5651.md) as listeners, with the same
[retention times](privacy.md). Blocked addresses can neither send nor watch.

Video runs on the main server only. [Edge servers](cluster.md) pass on radio stations.
