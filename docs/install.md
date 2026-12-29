# Installation

## What you need

- A Linux server, amd64 or arm64, with [Docker Engine](https://docs.docker.com/engine/install/) and the Compose plugin.
- 4 GB of memory. The statistics database may use up to 40 % of the memory. With 200 stations and 10,000
  listeners the engine alone used about 0.6 GB in our test.
- Two names in DNS that point to the server, for example `stream.example.com` and `panel.example.com`.
- These ports open to the internet:

| Port | For |
|---|---|
| 443 | Listeners, encoders with TLS, the panel |
| 80 | Let's Encrypt, and redirection to HTTPS |
| 8000 | Encoders and old players without TLS. Close it if you do not need it. |
| 1935 | Encoders of [video stations](video.md) that cannot use TLS. Not needed for OBS. |
| 9000 UDP | Encoders of video stations that use [SRT](video.md#srt), and viewers of those with [WebRTC](video.md#webrtc) |
| 8444 | Only with [several servers](cluster.md), and only for those servers |

The engine uses the network of the host directly, so other programs must not occupy these ports.
The clock of the server should be synchronised by NTP.

How much bandwidth: 128 kbps to 1,000 listeners are about 130 Mbps. A 1 Gbps line carries about 7,800 such listeners.

## Install

Run as root or as a member of the `docker` group. The folder must stay where it is:

```sh
git clone https://github.com/alptekinsunnetci/rootstation.git /opt/rootstation
cd /opt/rootstation
./install.sh
```

The script asks for

1. the domain for the streams,
2. the domain for the panel,
3. your e-mail address for Let's Encrypt,
4. whether you provide hosting services in Turkey. Only then the [5651 archive](5651.md) is installed.

Without ready-made images it builds them on the server, which takes a few minutes the first time.
At the end it shows the address of the panel and a **setup code**.

It can also run without questions:

```sh
STREAM_DOMAIN=stream.example.com PANEL_DOMAIN=panel.example.com ACME_EMAIL=you@example.com ./install.sh -y
```

The script writes two things that you must keep private: `.env` with the database passwords, and
`secrets/archive_key`. Running it again keeps them and updates the containers.

## First steps in the panel

1. Open the panel address, enter the setup code and create your administrator account.
2. Turn on two-factor sign-in under your name, and require it for others under **Users → Two-factor sign-in** if you like.
3. **Add station**. The id becomes part of the address and cannot be changed: `stream.example.com/radio1/canli`.
4. Copy the password that is shown. It is shown only once, but you can make a new one at any time.
5. Create an account for the station owner under **Users** and tick the station. They see only their own.
6. For statistics by country, enter a free MaxMind account under **Settings**.
7. Go through **Settings → Retention** and [Personal data](privacy.md).

Then set up the encoder: [Connecting encoders](encoders.md), or [Video stations](video.md).

## Try it without a domain

Leave the domains empty. The panel is then at `http://127.0.0.1:8080`, the streams at port 8000 of the
computer. To reach the panel from another computer, use an SSH tunnel:

```sh
ssh -L 8080:127.0.0.1:8080 you@server
```

You can enter the domains later under **Settings**. Docker Desktop for Windows and macOS is enough
to try it, if you turn on *host networking* in its settings. For real use take a Linux server.

Docker Desktop does not tell the engine who is connecting: all visitors seem to have the same address.
Countries, limits per address and blocks then do not work. On Windows `cmd/winproxy` solves this. It is a
small service that takes the public ports and passes the addresses on. Build it with
`GOOS=windows go build ./cmd/winproxy`, publish the ports of the engine on `127.0.0.1` only, start
`winproxy --forward 0.0.0.0:443=127.0.0.1:18443` and enter the address range of the Docker network under
[`proxy_protocol`](operations.md).

## Ready-made images

Each [release](https://github.com/alptekinsunnetci/rootstation/releases) comes with images for amd64 and arm64. The
server then downloads them instead of building, which is faster and needs less memory:

```sh
git clone --branch v1.3.0 https://github.com/alptekinsunnetci/rootstation.git /opt/rootstation
cd /opt/rootstation
IMAGE_PREFIX=ghcr.io/alptekinsunnetci/rootstation- VERSION=1.3.0 ./install.sh
```

The script writes both values to `.env`. For an existing installation add them there yourself and run `./update.sh`.

## Update

Make a [backup](operations.md#backup) and wait until it is complete. Then run this in the folder of the software;
`.env`, `secrets/` and `backups/` are not part of it.

```sh
git pull
./update.sh
```

With ready-made images take the files of the same release instead of `git pull`, for example
`git fetch --tags && git checkout v1.3.0`, and change `VERSION` in `.env` before `./update.sh`.

Panel, databases and the other services are replaced at once. That does not interrupt the radio streams. **Video** stations are
interrupted for some seconds, if there are any; encoders usually connect again by themselves.
Replacing the engine disconnects everybody for a few seconds. Choose the time in the panel under
**System → Engine update**. `./update.sh now` does not wait.

Until the engine has been replaced it may refuse settings that only the new version knows. The panel
shows this under System. The streams go on with the previous settings.

If you have edited files in `deploy/`, compare them with the new ones.

## Remove

```sh
docker compose --profile law5651 down       # stops everything and keeps the data
docker compose --profile law5651 down -v    # also deletes ALL data, including the 5651 archive
```

## When something does not work

| What you see | What to do |
|---|---|
| The panel has no certificate | Does the domain point here? Is port 80 reachable from outside? The reason is under **System → Certificates** and in `docker compose logs engine`. |
| `address already in use` in the log of the engine | Another web server occupies port 80 or 443. Stop it. |
| The encoder says 401 or "wrong password" | The user name must be `source`. After 10 wrong attempts the address has to wait 5 minutes. |
| The encoder says 403 or 404 | Is the mount spelled exactly as on the page of the station? Is the station switched off, or the bit rate over its quota? |
| "Streaming engine not reachable" in the panel | `docker compose ps` and `docker compose logs --tail 50 engine` |
| Lost administrator password | See [below](#lost-password) |

### Lost password

Another administrator can set a new one under **Users**. If there is none, run this on the server:

```sh
docker compose exec panel /panel reset-password you@example.com
```

It shows a new password, turns two-factor sign-in off for this account and ends its open sessions.
