# API

The panel itself uses this API, so your own customer panel can do everything that the panel can.

- Base address: `https://panel.example.com/api/v1`
- Requests and answers are JSON. Unknown fields in a request are refused.
- Times are RFC 3339, for example `2026-12-31T18:00:00Z`. Days are `2026-12-31`.
- A successful change without content answers `204`.

## Sign in with a key

Make a key in the panel under your name → **API keys**. It is shown once. Changing the password of the
account deletes its keys. Send it with every request:

```sh
curl -H "Authorization: Bearer rsbs_…" https://panel.example.com/api/v1/stations
```

A key has the rights of its account: the key of a station owner sees only their stations. Some things need a
person who signs in, and answer `403 no_key` or `403 forbidden` to a key: making and deleting keys, changing
the own password and second factor, creating or changing administrator accounts, and exporting the 5651 archive.

## Errors

```json
{"error": {"code": "mount_quota", "message": "the station has used up its mounts"}}
```

`code` stays the same between versions; `message` is for people.

| Status | Codes, among others |
|---|---|
| 400 | `invalid`, `station_id`, `weak_password`, `reason` (a reason is missing), `target_address`, `target_key` |
| 401 | not signed in, or the key is wrong or has expired |
| 403 | `forbidden`, `no_key` |
| 404 | `not_found`: also for stations of others |
| 409 | `no_passphrase`, `backup_running`, `exists`, `mount_quota`, `last_mount`, `station_id_used`, `video_station` (radio only), `recording_running`, `no_record_space`, `video_missing`, `video_engine` (the service or engine for video is missing or too old), `too_many_targets` |
| 429 | `too_many`: too many failed attempts |
| 502 | `engine`: the streaming engine does not answer |

## Example: create a customer

```sh
api() { curl -sS -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' -X "$1" "https://panel.example.com/api/v1$2" ${3:+-d "$3"}; }

# The answer has the source password. It is shown only now.
api POST /stations '{"id":"radio1","name":"Radio One","quotas":{"max_listeners":500,"max_mounts":2,"max_bitrate_kbps":192,"monthly_traffic_gb":2000}}'
# {"id":"radio1","source_password":"…"}

api POST /users '{"email":"owner@example.com","name":"","role":"owner","password":"a-long-password","stations":["radio1"]}'

# Suspend and resume the station
api PUT /stations/radio1/admin '{"disabled":true,"renditions":[],"quotas":{"max_listeners":500,"max_mounts":2,"max_bitrate_kbps":192,"monthly_traffic_gb":2000}}'
```

`PUT` replaces: send all fields, not only the changed ones. In quotas, 0 means no limit, except for `max_mounts`.

## Stations

*Owner* means that station owners can call it for their own stations.

| Request | Who | |
|---|---|---|
| `GET /overview` | owner | All own stations with live state, and the state of the engine |
| `GET /stations` | owner | The same list without the engine |
| `POST /stations` | admin | `id`, `kind` (`radio` or `video`; without it `radio`), `name`, `owners` (user ids), `quotas`. Makes the mount and the `source_password`, or the `stream_key` of a [video station](video.md). |
| `GET /stations/{id}` | owner | Settings, mounts, live state (`mounts[].live`, or `live` of a video station) and address for encoders |
| `PUT /stations/{id}` | owner | `name`, `description`, `genre`, `url`, `metadata_charset`, `hls_enabled`, `player_accent`, `player_background`, `player_mount`, `video` (only video stations: `low_latency`, `realtime` (WebRTC), `backup_minutes`) |
| `PUT /stations/{id}/admin` | admin | `disabled`, `renditions` (extra HLS bit rates: up to three of 48, 64, 96, 128, 192), `quotas`; of video stations `qualities` (heights: 1080, 720, 480, 360) and `record_gb` |
| `PUT /stations/{id}/page` | owner | The public page: `enabled`, `about` (plain text), `links` (up to 12 with `label` and `url`), `no_covers` (do not look up covers of the songs) |
| `DELETE /stations/{id}` | admin | The id cannot be used again, so that a new station does not inherit old statistics |
| `POST /stations/{id}/password` | owner | New source password or stream key; the old one stops working at once |
| `POST /stations/{id}/srt` | owner | Makes a new `passphrase` for [SRT](video.md#srt), shown only now. `DELETE` switches SRT off. |
| `POST /stations/{id}/targets` | owner | [Another platform](video.md#other-platforms): `name`, `url` (`rtmps://` or `rtmp://`), `key`, `enabled`. The station lists them as `targets`, without keys; their state is in `live.targets`. |
| `PUT`, `DELETE /stations/{id}/targets/{target}` | owner | An empty `key` keeps the old one, unless `url` changes |
| `GET /stations/{id}/profile?mount=live` | owner | [Connection profile](encoders.md#connection-profile) |
| `PUT /stations/{id}/backup-file?name=x.mp3` | owner | The file as the body, up to 200 MB; for a video station a video or a picture, up to 500 MB |
| `DELETE /stations/{id}/backup-file` | owner | |
| `PUT`, `DELETE /stations/{id}/logo` | owner | The picture as the body |

### Mounts

| Request | |
|---|---|
| `POST /stations/{id}/mounts` | `name`, `alias`, `max_listeners`, `fallback_mount`, `use_backup_file`, `fallback_title`, `hold_seconds`, `give_up_seconds` |
| `PUT /stations/{id}/mounts/{mount}` | The same without a new `name` |
| `DELETE /stations/{id}/mounts/{mount}` | |
| `GET /stations/{id}/recordings` | [Recordings](video.md#recordings) of a video station: `id`, `title`, `public`, `keep`, `link` (key in the address of one that is not public), `began`, `seconds`, `bytes`, `width`, `height`, `done`; and `bytes` of all |
| `PUT /stations/{id}/recordings` | `record`, `publish` (new ones are public), `keep_days` (0: until the space is needed) |
| `PATCH /stations/{id}/recordings/{recording}` | `title`, `public`, `keep`; what is missing stays |
| `DELETE /stations/{id}/recordings/{recording}` | Not while it is running (`recording_running`) |
| `GET /stations/{id}/recordings/{recording}/file` | The MP4 file, also in parts (`Range`) |
| `DELETE /stations/{id}/mounts/{mount}/source` | Disconnects the encoder; the mount of a video station is `video` |

### Listeners and statistics

| Request | |
|---|---|
| `GET /stations/{id}/listeners` | Connected now: country, provider, player, duration. `?ip=1` adds the full IP address, for administrators only, and is recorded. |
| `DELETE /stations/{id}/listeners/{listener}` | Disconnects one |
| `GET /stations/{id}/timeline?hours=24` | Listeners over time, up to 744 hours |
| `GET /stations/{id}/report?from=2026-12-01&to=2026-12-31&format=csv` | `format`: nothing for JSON, `csv` or `pdf`. Without dates: the last 30 days. `lang=en` or `lang=tr` chooses the language of the file. |
| `GET /stations/{id}/songs?from=…&to=…` | Songs with listeners at start and end, up to 500 |
| `GET /stations/{id}/report/now` | Connected listeners by country and city |
| `GET /report?from=…&to=…`, `GET /report/now` | All stations together, for administrators |

## Accounts, for administrators

| Request | |
|---|---|
| `GET`, `POST /users` | `email`, `name`, `role` (`admin` or `owner`), `password` (at least 10 characters), `disabled`, `stations`. The list also has `last_login`. |
| `PUT /users/{id}` | The same; an empty `password` keeps the old one; `reset_totp` removes the second factor |
| `DELETE /users/{id}` | |
| `GET /me`, `GET /api-keys` | For everybody: the own account and keys |
| `POST`, `PUT`, `DELETE /me/totp`, `POST /me/recovery-codes` | Set up, turn on (`code`) and off (`password`) two-factor sign-in; new recovery codes (`password`). Not with a key. Until it is set up where it is required, everything else answers `403 totp_setup` |

## Server, for administrators

| Request | |
|---|---|
| `GET /system` | Certificates, warnings, waiting records, last automatic deletion |
| `PUT /system/engine-update` | `at`: time at which a prepared engine starts, at most one month from now, or `null`; or `now`: `true` |
| `GET /settings`, `PUT /settings/{section}` | `{"value": {…}, "reason": "…"}`. Sections: `general`, `accounts` (`two_factor`: `""`, `admins` or `all` must use two-factor sign-in; not with a key), `limits`, `tls`, `retention`, `geo`, `law5651`, `home` (`html`: the page at `/` of the stream domain, at most 256 KB, empty for the built-in page; `directory`: list of the public pages at `/stations`), `backup`. Retention times need a reason. `backup` needs `password` and a person who signs in. |
| `GET /backups`, `POST /backups` | List with state; make one now |
| `DELETE /backups/{id}`, `POST /backups/{id}/download` | Both need `password`. The second gives a `ticket` for `GET /backups/download/{ticket}`, valid for 2 hours |
| `GET /blocks`, `POST /blocks`, `DELETE /blocks/{id}` | `prefix` (address or range), `reason`, `hours` |
| `GET /access-log?ip=203.0.113.7&from=…&to=…` | Connections of an address, for requests by the person or abuse. Recorded. `truncated` tells whether there are older ones. |
| `DELETE /access-log?ip=…&from=…&to=…` | Deletes them. The 5651 archive is not changed. |
| `GET /servers`, `POST /servers`, `PUT /servers/main`, `PUT`, `DELETE /servers/{id}` | [Edge servers](cluster.md) |
| `GET /archive`, `POST /archive/verify`, `POST /archive/export` | [5651 archive](5651.md) |
| `GET /audit?before=ID` | Activity log, 100 entries, newest first |

## Public addresses of the engine

These need no key.

| Address | |
|---|---|
| `https://stream.example.com/radio1/canli` | Stream, compatible with Icecast. Titles for players that ask with `Icy-MetaData: 1`. |
| `…/radio1/canli/hls.m3u8` | HLS |
| `…/radio1/player` | Web player, can be embedded |
| `…/radio1` | Public page, if the station has switched it on |
| `…/radio1/listen.m3u` | Playlist file for programs, if the page is on |
| `…/stations` | List of the public pages, if the administrator has switched it on |
| `…/radio1/logo` | Logo |
| `…/radio1/nowplaying.json` | `station`, `name`, `online`, `live`, `playing`, `title`, `codec`, `bitrate_kbps`, `stream`, `hls`, `listeners` (unless hidden); with a public page also `since`, `recent`, the last songs, and `cover`, the address of the current song's cover once it is found |
| `…/tv1/live.m3u8` | HLS of a [video station](video.md) |
| `…/tv1/whep` | [WebRTC](video.md#webrtc) by WHEP: `POST` an SDP offer (`application/sdp`), get `201` with the answer; `DELETE` the address in `Location` to end. `406`: no H.264 in the offer, `409`: not on air or not available now, `503`: a limit is reached |
| `…/tv1/status.json` | `online`, and `webrtc` when it can be used now |
| `…/status-json.xsl` | All mounts in the format of Icecast 2.4, unless switched off |
| `…/admin/metadata?mount=…&mode=updinfo&song=…` | Sets the title, with the source password |

`nowplaying.json` may be read from other web sites. Please ask no more often than every 5 seconds.
