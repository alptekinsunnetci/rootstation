<div align="center">

<img src="web/public/logo.svg" alt="rootStation" width="220">

# rootStation Broadcast Server

**Radio and live video on your own server, with a web panel for you and for every station owner.**

For radio it takes the place of Icecast or SHOUTcast: your encoders connect as before, and your listeners stay
connected even when an encoder drops out. For video it takes the stream of OBS Studio and brings it to every browser.

[![CI](https://github.com/alptekinsunnetci/rootstation/actions/workflows/ci.yml/badge.svg)](https://github.com/alptekinsunnetci/rootstation/actions/workflows/ci.yml)
[![Licence: free to use](https://img.shields.io/badge/licence-free_to_use-c92a5b)](#licence)
![Go 1.27](https://img.shields.io/badge/Go-1.27-00add8?logo=go&logoColor=white)
![Docker Compose](https://img.shields.io/badge/Docker-Compose-2496ed?logo=docker&logoColor=white)
![amd64 and arm64](https://img.shields.io/badge/platform-amd64_%7C_arm64-555)

**English** · [Türkçe](README.tr.md)

[Quick start](#quick-start) · [Features](#features) · [Screenshots](#screenshots) · [How it works](#how-it-works) · [Documentation](#documentation) · [Licence](#licence)

</div>

![Overview of all stations in the panel](docs/images/stations.png)

## Quick start

You need [Docker](https://docs.docker.com/engine/install/) with the Compose plugin.

```sh
git clone https://github.com/alptekinsunnetci/rootstation.git
cd rootstation
./install.sh
```

The script asks for two domains, builds the images, starts everything and prints the address of the panel with a
setup code. The first build takes a few minutes; with the [ready-made images](docs/install.md#ready-made-images) of a
release it takes about one.

**Only trying it out?** Leave the domains empty. The panel is then at `http://127.0.0.1:8080` and the streams are at port 8000.

**For real use** take a Linux server (amd64 or arm64, 4 GB of memory), two domain names that point to it, and open
the ports 80, 443 and 8000. The certificates come by themselves. Step by step: [docs/install.md](docs/install.md)

Then add a station in the panel and enter this in your encoder:

| Setting | Value |
|---|---|
| Server type | Icecast 2 |
| Address and port | `stream.example.com`, `443` with TLS or `8000` without |
| Mount | `/radio1/canli`, as shown on the **Connection** page of the station |
| User name | `source` |
| Password | shown once when you add the station |
| Format | MP3, AAC, Ogg Vorbis, Opus or FLAC |

Details for BUTT, Mixxx, Liquidsoap, AzuraCast and rootStation: [docs/encoders.md](docs/encoders.md)

**For video** choose *Video* when you add the station. In OBS Studio enter `rtmps://stream.example.com:443/live` as the server and
the stream key from the **Connection** page. The settings for picture and sound: [docs/video.md](docs/video.md)

## Features

**Radio**

- **Audio is passed on as it arrives**, without encoding it again: MP3, AAC, Ogg Vorbis, Opus and FLAC.
- **An encoder that drops out does not end the stream.** A short hold is followed by a backup mount, then by a backup
  file; when the encoder returns, so does the programme. Listeners stay connected.
- **Two ways to listen** from the same source: an Icecast-compatible stream and HLS, which survives a change between
  Wi-Fi and mobile data. Lower HLS qualities can be added per station.
- **HTTPS by itself.** Certificates from Let's Encrypt are obtained and renewed without interrupting the stream.
- **Several servers.** Edge servers share the listeners. When one fails, its listeners move to another.

**Video**

- **Radio or video** is chosen when a station is added. A video station takes H.264 and AAC from OBS Studio and others by RTMP,
  encrypted (RTMPS) on the port of HTTPS, and serves low-latency HLS.
- **The right quality for every line.** Smaller versions can be made of the stream, and the player switches between them.
- **SRT** for mobile and distant encoders: always encrypted, and what is lost on the way is sent again.
- **WebRTC** shows viewers the picture almost at once, for programmes that talk with them.
- **Other platforms.** The server passes the stream on to YouTube, Twitch and others, so the encoder sends it only once.
- **Recordings** of every broadcast, to watch later on the public page or to download, and a **backup video** when the
  encoder drops out.
- **Its own service.** Whatever happens to video, the radio streams go on.

**For stations and their listeners**

- **A web player** for every station, ready to paste into a web site.
- **A public page** for every station that wants one, with a large player, covers of the songs, the last
  songs and links.
- No cookies, and the pages load nothing from other companies. Covers are found and passed on by your own server.

**For the people who run it**

- **Panel in English and Turkish** for server administrators and station owners, with quotas, two-factor sign-in (optional or required) and
  an activity log.
- **Statistics** by country, city, network, player and song, with a map of the world and PDF and CSV reports. They contain no IP addresses.
- **Encrypted backups** by schedule, also to an S3 storage in another place.
- **[An API](docs/api.md)** for everything that the panel does.
- **Traffic records under Turkish law no. 5651** as an optional, encrypted archive.

Not included, on purpose: AutoDJ, billing and reseller accounts. Not supported: the SHOUTcast protocol.

## Screenshots

| A station's statistics | What an encoder needs |
|:---:|:---:|
| ![Listeners over time, countries and cities](docs/images/statistics.png) | ![Connection details and the web player](docs/images/connect.png) |

| The public page of a station | On a phone |
|:---:|:---:|
| ![Public page with player, last songs and links](docs/images/page.png) | <img src="docs/images/page-phone.png" alt="The same page on a phone" width="260"> |

| Where the listeners are |
|:---:|
| ![Map of the world, coloured by the number of listeners](docs/images/map.png) |

The stations, songs and figures in the pictures are made up.

## How it works

```mermaid
flowchart LR
    enc["Radio encoders<br>BUTT, Mixxx, Liquidsoap …"] -->|Icecast 2| engine
    cam["Video encoders<br>OBS Studio …"] -->|RTMP, SRT| engine
    engine["<b>Engine</b><br>streams, HLS, HTTPS, player"] -->|stream, HLS, WebRTC| lis["Listeners<br>and viewers"]
    engine -.-> edge["Edge servers<br>(optional)"] -.-> lis
    you["Administrators and<br>station owners"] -->|HTTPS| engine
    engine <-->|socket| panel["<b>Panel</b><br>web interface and API"]
    engine <--> media["<b>Media</b><br>ffmpeg"]
    engine <--> video["<b>Video</b><br>with ffmpeg beside it"]
    video -.-> other["YouTube, Twitch …<br>(optional)"]
    panel --> pg[("PostgreSQL<br>settings")]
    panel --> ch[("ClickHouse<br>statistics")]
    backup["<b>Backup</b>"] --> pg & ch
    backup -.-> s3[("S3 storage<br>(optional)")]
```

Engine and video service are Go programs written from scratch. The engine keeps the streams running when the panel or a database is
down; statistics wait on its disk until they can be collected. Every part runs in its own container, without root and
with a read-only file system. No container has access to Docker.

## What it can carry

Measured on one virtual machine with 16 processor cores and 16 GB of memory. Listeners and server shared the machine,
so this shows the software, not a network line.

| 200 stations, 10,000 listeners at 128 kbps, 1 hour | |
|---|---|
| Listeners disconnected, audio frames missing | 0, 0 |
| Processor | 1.5 cores on average |
| Memory of the engine | 602 MB |
| Delay from encoder to listener | below 0.53 s for 99 % |

Method, and how to measure your own server: [docs/operations.md](docs/operations.md#load-test)

For video the line of the server is the limit: every viewer needs the whole bit rate of the stream.
[How many viewers](docs/video.md#how-many-viewers)

| Video, delay in Chrome on the same computer, keyframe interval 2 seconds | |
|---|---|
| WebRTC | 0.2–0.5 s |
| Low-latency HLS | 1.7–1.8 s |
| HLS | 3.3–3.7 s |

## What has been tested

The software is new. Try it next to your present server first.

| Tested on one computer, in containers | Result |
|---|---|
| BUTT, Mixxx, Liquidsoap, AzuraCast (remote relay) and ffmpeg as encoders, titles with Turkish letters | [works](docs/encoders.md#tried-with) |
| Encoder drops out, backup file, return | listeners stay connected |
| Certificate renewed (test CA) with 200 HTTPS listeners | no interruption |
| Player with MP3 and AAC, by stream and by HLS, in Chrome; MP3 also in Firefox and WebKit, the engine of Safari | works |
| Ogg Vorbis, Opus, FLAC and FLAC in Ogg in Chrome; Opus and FLAC also in Firefox and WebKit | works |
| Encrypted backup, sent to an S3 storage (versitygw) and restored into a new installation | same contents |
| Edge server stopped with a listening browser | it moves to another server |
| Video by RTMP, RTMPS and SRT from ffmpeg; HLS and WebRTC in Chrome, HLS in Firefox | works |
| Video recorded and watched later, smaller qualities, backup video, sent on to a second RTMP server | works |

**Not tested yet:** rootStation Studio as an encoder, commercial S3 providers, backups of many gigabytes, arm64
hardware (the images start under emulation), servers in different data centres. For video: OBS Studio itself, iPhone and
Safari, the real YouTube, Twitch and Facebook, WebRTC in Firefox and across the internet. Reports are welcome.

## Documentation

| | |
|---|---|
| [Installation](docs/install.md) | Requirements, first start, updates, removal |
| [Connecting encoders](docs/encoders.md) | BUTT, Mixxx, Liquidsoap, AzuraCast, rootStation |
| [Video stations](docs/video.md) | Settings for OBS Studio, delay, bandwidth |
| [Operation](docs/operations.md) | Backup and restore, settings, monitoring, many listeners |
| [Several servers](docs/cluster.md) | Main server and edge servers |
| [API](docs/api.md) | For your own programs |
| [Security](docs/security.md) | What is protected and how, and how to report a problem |
| [Personal data](docs/privacy.md) | What is stored for how long, with templates for your documents |
| [5651 kaydı](docs/5651.md) (Turkish) | For hosting providers in Turkey |
| [Contributing](CONTRIBUTING.md) | How the code is laid out, how to run the tests |

## Licence

[rootStation Community License](LICENSE). The source code is open to read, but this is not an "open source" licence in the
sense of the OSI, because it limits what may be done with modified versions.

| | Unmodified | Modified by you or by others |
|---|:---:|:---:|
| Private use, hobby, teaching, research | ✅ | ✅ |
| Commercial use: your station, your business, hosting for customers | ✅ | ❌ |
| Passing it on under the same licence | ✅ | ✅ not commercially |
| Selling it or offering it as a commercial service | ✅ | ❌ |

Settings, logos, colours, your own home page, and programs that use the API are not modifications.
For a commercial licence for a modified version, write to [destek@rootstation.com](mailto:destek@rootstation.com).
Only the text in [LICENSE](LICENSE) is binding.

The software of others keeps its own licences; their texts are in every image in the file `/THIRD_PARTY_LICENSES`. The
media image also contains ffmpeg from Alpine Linux. PostgreSQL and ClickHouse run in their own, unchanged images. GeoLite
databases are not included; every installation downloads them with its own MaxMind account.

---

<div align="center">

Made by the people behind [rootStation Studio](https://rootstation.com), broadcast automation for FM and internet radio.

</div>
