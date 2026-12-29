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

### SRT

SRT is better than RTMP over mobile data and long distances, because what is lost on the way is sent again. Many mobile
encoders and hardware devices know it, OBS Studio too. On the page **Connection** click **Make SRT address**. It is shown
once and contains the passphrase:

`srt://stream.example.com:9000?streamid=tv1&passphrase=…`

- In OBS Studio enter it as **Server** and leave the stream key empty.
- Devices with separate fields need host, port 9000, mode *caller*, stream ID (the id of the station) and passphrase.
- The stream must be MPEG-TS with H.264 and AAC, as most devices send it. It is always encrypted; without a passphrase nobody is let in.
- Open port **9000 UDP** to the internet. The server listens there only while there is a video station.

The server waits at least 1 second, and up to 8 if the encoder asks for it (`latency`), for what was lost. This costs no
delay while nothing is missing. The page of the station shows how much was lost and sent again. In our test with 10 % loss
in both directions the picture was complete.

## Other platforms

On the page **Platforms** you can add up to five other platforms, such as YouTube, Twitch or Facebook. You send your stream only
once, to this server, and it passes it on. Enter the server address and the stream key that the platform shows you.

- The platforms get the picture exactly as the encoder sends it. Mind their limits for bit rate and size.
- Sending begins and ends with your broadcast. If the encoder drops out, the platforms get the [backup video](#backup-video), too.
- When a platform drops the connection, the server tries again after 5 seconds, then less often, at least once a minute.
  This never holds up your own viewers.
- Every platform needs the bit rate of the stream once more on the line of the server. It does not count for the traffic quota of the station.
- The keys are encrypted in the database and are never shown again.

We have tried this between our own servers and with ffmpeg, but not with accounts at YouTube, Twitch or Facebook.

## Backup video

On the page **Connection** you can upload a video or a picture, for example with "We will be right back". Viewers see it in a
loop when the encoder has been away for 3 seconds, and for at most 10 minutes; the settings of the station change that. It
does not start when the encoder ends the broadcast properly. The server converts the file to 720p; videos may have up to
10 minutes and 500 MB. It is not part of recordings.

## Viewers

| Address | What |
|---|---|
| `https://stream.example.com/tv1` | Public page, if it is switched on |
| `https://stream.example.com/tv1/player` | Player for an `<iframe>`; the page of the station has the code |
| `https://stream.example.com/tv1/live.m3u8` | HLS for apps and players such as VLC |

Without more settings everyone gets the picture that the encoder sends. An administrator can switch on **more qualities**, see below.

With **low latency** in the settings of the station, viewers are about 2 to 4 seconds behind, without it 4 to 10.
In our test, with Chrome on the same network and a keyframe every 2 seconds, it was 1.7 and 3.7 seconds. Phones and
slow lines need more.

### WebRTC

With **WebRTC** in the settings of the station, viewers see the picture almost at once, for programmes in which you talk with
them or for auctions and games. In our test with Chrome on the same computer they were 0.2 seconds behind; the way
through the internet comes on top.

- Open port **9000 UDP** to the internet, the same as for [SRT](#srt). Behind a router that translates addresses, forward it and
  set the domain of the streams, because the server tells browsers the addresses that the DNS has for it.
- The encoder must not use **B-frames**, because browsers cannot show them by WebRTC. In OBS Studio with x264 choose the tune *zerolatency*; with NVENC,
  Quick Sync or AMF set *Max B-frames* to 0. The page of the station says so when it finds B-frames.
- Set the keyframe interval to 2 seconds or less. New viewers wait for the next keyframe.
- The player uses HLS by itself where WebRTC does not work: when a network blocks UDP, the browser has no H.264 for WebRTC, the
  encoder uses B-frames, or the line of the viewer is too slow.
- Viewers by WebRTC always get the picture of the encoder, without [more qualities](#more-qualities), and always from the main
  server, not from [edge servers](#several-servers). For many viewers HLS is the better choice.
- In our test 300 viewers of a stream with 1.4 Mbps received 406 Mbps without a lost packet. With 350 viewers up to 3 % of the packets were
  lost and with 400 between 10 and 18 %, which is too much. The server had 16 cores and ran the test viewers, too.
- The sound is converted to Opus with 128 kbps, only while somebody watches by WebRTC.

`https://stream.example.com/tv1/whep` is the address for other programs that receive WebRTC by WHEP. The connection is
always encrypted. Recordings and other platforms are not affected.

The player starts without sound when the browser does not allow sound before a click. Add `?autoplay=0` to the
address of the player if it should wait for a click.

## More qualities

In the settings of a station an administrator can add 1080p, 720p, 480p and 360p. The player then chooses what fits the
line of the viewer, and viewers can choose themselves. Only qualities that are smaller than the incoming picture are made:

| Quality | Bit rate up to 35 pictures per second | Above |
|---|---|---|
| 1080p | 4,500 kbps | 6,300 kbps |
| 720p | 2,500 kbps | 3,500 kbps |
| 480p | 1,200 kbps | 1,680 kbps |
| 360p | 700 kbps | 980 kbps |

Making them needs much processor time while the station is on air. In our test with a noisy test picture, one 1080p stream at 30
pictures per second with 720p, 480p and 360p kept 2 to 3 processor cores busy. A server with 16 cores carried four of them; with five it
fell behind. That is why the limit is one stream for every 4 cores. `MAX_TRANSCODERS` in `.env` changes it. When there is no place
left or the server is too slow, viewers get the picture of the encoder only, and the page of the station says so.
The radio streams always go first.

## Recordings

Switch on **Record** on the page **Recordings** of the station. From then on every broadcast is kept, also one that is
running at that moment. If the encoder drops out and comes back within 30 seconds, it stays one recording. A new
file begins after 12 hours, when the encoder changes the size of the picture, and when half of the space that is not taken by kept recordings is used.
Recordings under 10 seconds are not kept.

- A recording can be shown on the public page, or watched only by people who have its address. The address of one that
  is not public contains a key; pass it on only to those who should watch.
- For a web site use the player with `?v=` and the last part of the address:
  `https://stream.example.com/tv1/player?v=20260131-190000-1a2b3c4d`.
- `https://stream.example.com/tv1/recordings.json` lists the public ones for your own pages.
- **Download** gives the MP4 file as the encoder sent it.

An administrator sets the space of each station, 20 GB for a new one: about 7 hours at 6 Mbps or 15 hours at 3 Mbps. When
it is used up, the oldest recordings are deleted, but not those marked **Keep**. Nothing is recorded while less than 5 GB of the disk are
free. People who watch recordings count for the limits below, but not as viewers of the broadcast.

Recordings are not part of the [backup](operations.md#backup) of the panel. Those of a deleted station are removed after a week.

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

One viewer can fetch about a minute of the stream at once, and over a longer time twice the bit rate limit of the station. Players need
less. An encoder whose clock jumps more than five times within ten seconds is disconnected, and the page of the station shows why.

## Several servers

[Edge servers](cluster.md) pass on video, too. The encoder sends to the main server, and viewers get their addresses from it as
always. An edge fetches every piece of the stream once and gives it to all of its viewers. In our test 30 viewers on an edge
received 25.5 MB while the main server sent 0.85 MB.

- Pages, recordings and pictures always come from the main server. Only the live stream goes through the edges.
- Limits, statistics and records are kept on the main server for all viewers. It needs a small part of its line for this.
- The highest traffic of video in the settings applies to every server for itself.
- When an edge fails, the player goes to another server by itself. In our test with containers on one computer the picture stood still for 3 to 4 seconds
  when the edge was killed, and for 3 to 7 when it hung.
