# Connecting encoders

The page of your station shows all values with a button to copy them. In every program choose
**Icecast 2** as the server type.

| Setting | Value |
|---|---|
| Server | `stream.example.com` |
| Port | `443` with TLS/SSL, or `8000` without |
| Mount | `/radio1/canli` |
| Mount for programs that accept only one part | `/radio1_canli` |
| User name | `source` |
| Password | The source password of the station |
| Format | MP3, AAC (ADTS), Ogg Vorbis, Opus, FLAC, or FLAC in Ogg |

A new station has the mount `canli`, which is Turkish for "live". You can add others with names of your own under
**Mounts and backup**.

Use port 443 if the program can do it. On port 8000 the password can be read on the way.

Each station has one password. It does not work for other stations. If it is lost, make a new one on the page
of the station; the old one stops working at once.

One encoder can be connected to a mount at a time. If a second one tries, it is refused. If the first one
is stuck and has sent nothing for 3 seconds, the second one takes over.

## rootStation

Add an Icecast output with the values above, choose the format, and turn on the encrypted
connection with port 443. If the mount with two parts is not accepted, use `/radio1_canli`.

*This has not been tried with rootStation itself yet. Its Icecast output should work without changes,
because the programs below use the same method.*

## BUTT

Settings → Main → Server → Add:

- Type: Icecast. Address: `stream.example.com`. Port: `443`. Tick **Use SSL/TLS**.
- Icecast mountpoint: `radio1/canli`. Icecast user: `source`.

Settings → Audio: choose the codec. BUTT shows the number of listeners.

## Mixxx

Preferences → Live Broadcasting:

- Type: Icecast 2. Host: `stream.example.com`. Port: `8000`. Mount: `/radio1/canli`. Login: `source`.
- Format: MP3 was tried.
- Set the metadata encoding to **UTF-8**. Otherwise Mixxx itself replaces letters such as ş and ğ with a question mark.

Mixxx 2.5 connects without TLS, therefore port 443 does not work with it.

## Liquidsoap

```ruby
output.icecast(%mp3(bitrate=128),
  host="stream.example.com", port=443, transport=http.transport.ssl(),
  password="…", mount="/radio1/canli", source)

# AAC
output.icecast(%ffmpeg(format="adts", %audio(codec="aac", b="96k")), format="audio/aac",
  host="stream.example.com", port=443, transport=http.transport.ssl(),
  password="…", mount="/radio1/canli", source)

# Opus; %vorbis and %ogg(%flac) work the same way
output.icecast(%opus(bitrate=96),
  host="stream.example.com", port=443, transport=http.transport.ssl(),
  password="…", mount="/radio1/canli", source)
```

## Which format

| Format | Good for | To know |
|---|---|---|
| MP3 | Every player and radio set | |
| AAC | The same quality with less data | |
| Opus | The best quality for little data | Old radio sets do not play it |
| Ogg Vorbis | Players that already use it | Old radio sets do not play it |
| FLAC | Sound without loss | 700 to 1,000 kbps per listener; raise the bit rate limit of the station (320 kbps for new stations), or the encoder is disconnected |

Ogg formats carry the song title inside the sound. The server passes it on and shows it in the panel and on the player.
A title sent with the [separate call](#song-titles) appears there too, but not in the programs of Ogg listeners.
For HLS the server makes an AAC copy; see [Operation](operations.md#ogg-opus-and-flac).

## AzuraCast

You can send the program of an AzuraCast station to this server at the same time, and so try it without
moving your listeners. In AzuraCast, add a **Remote Relay** to the station:

| Setting | Value |
|---|---|
| Type | Icecast |
| Station listening URL | `https://stream.example.com` (with `https://` AzuraCast sends encrypted) |
| Mount point | `/radio1/canli` |
| Broadcast AutoDJ to the remote station | on, MP3 or AAC |
| Remote station source port | 443 |
| Source user name, password | `source` and the source password from the panel |

Leave the administrator password empty. AzuraCast then shows the number of listeners on this server, too; it
asks for it several times a minute. AzuraCast refuses addresses in a private network unless its system settings
allow them.

## ffmpeg

```sh
ffmpeg -re -i music.mp3 -c:a libmp3lame -b:a 128k -content_type audio/mpeg -f mp3 \
  -tls 1 icecast://source:PASSWORD@stream.example.com:443/radio1/canli
```

## Song titles

Titles go the same way as with Icecast, and these programs send them by themselves, except ffmpeg. Your own program can call:

```sh
curl -u source:PASSWORD "https://stream.example.com/admin/metadata?mode=updinfo&mount=/radio1/canli&song=Artist%20-%20Title"
```

Titles that are not UTF-8 are read as Turkish (Windows-1254). You can choose another character set in the
settings of the station.

## When the encoder drops out

1. **Hold**, 5 seconds: listeners hear what is still in their buffer. If the encoder returns, they hardly notice.
2. **Backup mount**: if you have chosen one and it is live, listeners move to it. Send it from a second
   computer or connection to `/radio1/backup`.
3. **Backup file**: otherwise the uploaded file plays in a loop.
4. When the encoder is back, listeners return to it.

Without any backup the hold lasts 30 seconds; then listeners are disconnected. The backup must have the same format as the
live stream. An uploaded file is converted automatically; a backup mount you have to set up with the
same codec, sample rate and channels.

## Connection profile

**Download connection profile** gives a file with all values except the password. rootStation Studio can
use it later; other programs may as well.

```json
{
  "type": "rootstation-connection-profile", "version": 1,
  "station": "radio1", "name": "Radio One", "protocol": "icecast",
  "host": "stream.example.com", "port": 443, "tls": true,
  "mount": "/radio1/canli", "mount_alias": "/radio1_canli", "username": "source",
  "formats": ["audio/mpeg", "audio/aac", "audio/ogg", "audio/flac"], "max_bitrate_kbps": 192,
  "metadata": "icecast", "now_playing_url": "https://stream.example.com/radio1/nowplaying.json"
}
```

`now_playing_url` tells whether the station is live, the current title and the number of listeners.

## Tried with

With and without TLS, a mount with two parts, and titles with Turkish letters, unless noted:

| Program | Result |
|---|---|
| BUTT 1.45 | works with MP3; AAC not tried, because that package had no AAC encoder |
| Mixxx 2.5 | works with MP3, without TLS |
| Liquidsoap 2.4.2 | works with MP3 and AAC, by SOURCE and PUT |
| ezstream 1.0 with libshout 2.4.6 | works with MP3, also with the short mount |
| AzuraCast 0.24.3, remote relay | works with MP3, and with AAC over TLS |
| ffmpeg 7 | works with MP3 and AAC; titles with the call above |

`sh scripts/test-encoders.sh` repeats this, except for Mixxx and AzuraCast.
