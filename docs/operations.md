# Operation

- [Backup](#backup) and [restore](#restore)
- [Settings](#settings)
- [Many listeners](#many-listeners)
- [Load test](#load-test)
- [Monitoring](#monitoring)
- [Disks and logs](#disks-and-logs)

## Backup

In the panel under **Administration → Backups**: choose a passphrase, a time and how many backups to keep. The
service `backup` then saves everything into one encrypted file, reads it back once to check it, and deletes the
oldest. The streams and the panel go on meanwhile. **Back up now** makes one at once.

- **Write the passphrase down outside of the server.** Nobody can open a backup without it. A new passphrase
  applies to new backups only.
- **Send every backup to a storage in another place**: any storage with the S3 protocol. Give the key rights for this
  one bucket only. The files are encrypted before they leave the server.
- Backups made by hand are counted separately, so they never push out the scheduled ones.
- If the server was off at the chosen time, the backup is made as soon as it runs again. A backup that failed is
  tried again after 30 minutes, three times in all.
- You can download and delete backups in the panel with your password.
- The files are in the Docker volume `backups`. For another disk set `BACKUP_DIR=/mnt/backups` in `.env`; the folder
  must belong to the user 10001 (`chown 10001 /mnt/backups`).
- A backup needs free space of about twice the size of the data for a moment.

The file has the format of [age](https://age-encryption.org), so it can also be opened without this software:
`age -d FILE.tar.gz.age | tar -xz`.

### Without the panel

```sh
./backup.sh
```

This writes `backups/rootstation-DATE.tar.gz`, which is **not encrypted**, with settings (`.env`, `deploy/engine.json`, `deploy/tsa-ca.pem`),
accounts, statistics, uploaded files, the data of the engine with all certificates and, if installed, the 5651 archive. The streams continue; the panel stops for a moment
(about 20 seconds in our test with little data). Backups of the script older than 7 days are deleted;
`BACKUP_DAYS=14 ./backup.sh` keeps them longer. The file contains passwords and keys: encrypt it before you store it with somebody else.

### What to know about both

- Store a copy on another computer. A backup on the same disk does not help when the disk fails.
- Two things are left out on purpose: the access log with full IP addresses, because a backup must not
  outlive its retention time, and `secrets/archive_key`. **Without this key the 5651 archive cannot be
  read.** Keep a copy of it in a third place.
- Backups are personal data too. Do not keep them longer than the times you have promised.

## Restore

Unpack the same version of the software into an empty folder on the new server. If the backup has a
5651 archive, put its key at `secrets/archive_key` first. Then:

```sh
./restore.sh rootstation-20261228-040000.tar.gz.age
```

It asks for the passphrase. Files of `backup.sh` work the same way. If the passphrase is wrong, nothing is changed.

The script refuses to overwrite an existing installation. If it stops half-way, it prints the command that
removes what it had restored; your backup file stays as it is. Test it once before you need it.

## Settings

Nearly everything is set in the panel. Some things belong to the server and are in files:

**`.env`** (then run `docker compose up -d`):

| Name | Meaning |
|---|---|
| `STREAM_DOMAIN`, `PANEL_DOMAIN`, `ACME_EMAIL` | Used at the first start only. Later change them in the panel. |
| `SERVER_ID` | Written into every record. Do not change it afterwards. |
| `PANEL_BIND` | Where the panel listens without HTTPS. Leave it at `127.0.0.1:8080` if you can: on any other address passwords travel unencrypted. The panel then also ignores the address reported by the engine, so everybody behind the same proxy shares one limit for wrong passwords. |
| `MAX_ENCODERS` | Most extra HLS qualities at the same time. Empty: 8 per processor core. |
| `SOURCE_CODE_URL` | Where the links "Source code" lead. Set it to your own repository if you have changed the software. |
| `ARCHIVE_TIMEZONE`, `NTP_SERVER` | See [5651](5651.md) |
| `IMAGE_PREFIX`, `VERSION` | See [ready-made images](install.md#ready-made-images) |
| `BACKUP_DIR` | Folder for the [backups](#backup) of the panel. Empty: a Docker volume. |
| `MAX_TRANSCODERS` | Most video stations with [more qualities](video.md#more-qualities) at the same time. Empty: 1 per 4 processor cores. |
| `VIDEO_MEMORY` | Most memory for video stations. The service keeps the last half minute of every stream, about 30 MB with 8,000 kbps; viewers and other platforms need some more. When it runs out only the video stations are interrupted. Default: `4g`. |
| `FORWARD_PRIVATE` | `1` lets video stations send to [other platforms](video.md#other-platforms) in private networks, too. Empty: only to the internet, so that station owners cannot reach your internal servers. |
| `RECORD_DIR` | Folder for the [recordings](video.md#recordings) of video stations. It must belong to user 10001. Empty: a Docker volume. |
| `CLICKHOUSE_VERSION` | Version of the statistics database |

**`deploy/engine.json`** (then run `docker compose restart engine`, which disconnects listeners for a moment):

| Name | Default | Meaning |
|---|---|---|
| `listen` | `[":8000"]` | Ports without TLS |
| `max_connections` | 50000 | All connections together |
| `max_connections_per_address` | a tenth of the above | Connections of one IP address |
| `write_timeout_seconds` | 20 | A listener whose connection does not move for so long is disconnected. One that vanishes without closing the connection, for example a phone without network, still counts for up to about a minute, because the send buffers fill first |
| `source_timeout_seconds` | 10 | The same for an encoder |
| `send_buffer_bytes` | 65536 | Send buffer of each listener |
| `spool_max_bytes` | 10 GiB | Largest size of records waiting on the disk, for each kind |
| `trusted_proxies` | none | Address ranges of proxies whose `X-Forwarded-For` header is believed |
| `proxy_protocol` | none | Address ranges of TCP proxies in front of the engine that send the PROXY protocol, version 1 (for example HAProxy with `send-proxy`). The client address they report is believed, so nobody else may reach the ports from these addresses |
| `tls.cert_file`, `tls.key_file` | none | Your own certificate in place of Let's Encrypt |

The files must be readable inside the container; `/var/lib/rootstation` is its data volume.

Limits for listeners in the panel under **Settings → Limits**: at most 100 connections per IP address
are allowed from the start. Many listeners can share one address, for example in a company or behind
a mobile network. Raise the number if listeners are turned away, visible as
`rsbs_listeners_rejected_total`.

## Ogg, Opus and FLAC

They are passed on unchanged like MP3 and AAC. HLS cannot carry them, therefore the server makes an AAC copy for HLS while
the encoder is connected: 128 kbps, or 192 kbps for FLAC. The copy uses processor time like an extra quality and counts
towards `MAX_ENCODERS`. It is used by HLS listeners and by browsers that do not play the format. If the station does
not offer HLS, there is no copy.

FLAC needs much bandwidth: about 700 to 1,000 kbps per listener.

## Extra qualities

The administrator can add up to three lower HLS bit rates per station. Listeners with a weak
connection then get less data. This is the only thing that needs noticeable processor time. Measured
per station and quality on our test computer:

| Quality | Share of one processor core |
|---|---|
| 64 kbps from an MP3 station | about 2 % |
| 64 kbps from an AAC station | about 5 % |

If the encoder of an extra quality stops, the main quality goes on.

## Many listeners

The bandwidth is usually the first limit; see [Installation](install.md#what-you-need). Beyond it:

- Raise `max_connections` if you expect more than about 40,000 listeners. The container may open 200,000 files
  (`ulimits` in `docker-compose.yml`).
- If the kernel tracks connections, its table must be large enough. Compare the two numbers while many
  people are listening:

  ```sh
  sysctl net.netfilter.nf_conntrack_count net.netfilter.nf_conntrack_max
  ```

  To raise it: `echo 'net.netfilter.nf_conntrack_max = 524288' >/etc/sysctl.d/90-stream.conf && sysctl --system`
- When one server is no longer enough, add [edge servers](cluster.md).

## Load test

You can measure what your own server can do. This starts a second, separate engine on other ports of
the same machine and removes it afterwards:

```sh
sh scripts/loadtest.sh -sources 200 -listeners 10000 -duration 1m     # first try
sh scripts/loadtest.sh -sources 200 -listeners 10000 -duration 1h     # the real test
```

The program checks every audio frame that each listener receives. It fails if a listener is
disconnected or misses audio. Listeners and server share the machine, so this measures the software and
not your line. Do not run it on a server that is on air.

Result on our test computer, a virtual machine with 16 processor cores and 16 GB of memory, 29 December 2026:

| | |
|---|---|
| Load | 200 streams, 10,000 listeners at 128 kbps, plus 100 that read too slowly or not at all |
| Duration | 1 hour, 1.38 billion audio frames received |
| Disconnected listeners, missing frames | 0, 0 |
| Bandwidth | 1,277 Mbps |
| Processor | 1.5 cores on average |
| Memory of the engine | 602 MB, reached after 2 minutes and constant from then on |
| Delay from encoder to listener | half of the listeners below 0.3 s, 99 % below 0.53 s, longest 0.61 s |

The slow listeners skipped 226,997 pieces of audio without any effect on the others.

## Monitoring

The panel shows warnings under **System**. For your own monitoring the engine offers Prometheus metrics on
the server itself: `http://127.0.0.1:8010/metrics`. The port cannot be reached from outside; run the
collector on the same server or use a tunnel.

```yaml
scrape_configs:
  - job_name: rootstation
    static_configs: [{ targets: ["127.0.0.1:8010"] }]
```

| Metric | Meaning |
|---|---|
| `rsbs_listeners`, `rsbs_sources`, `rsbs_connections` | Connected now |
| `rsbs_connections_refused_total`, `rsbs_listeners_rejected_total` | Turned away because of a limit |
| `rsbs_listener_disconnects_total{reason}` | Ended listeners by reason |
| `rsbs_listeners_redirected_total` | Sent to edge servers |
| `rsbs_auth_failures_total` | Wrong encoder passwords |
| `rsbs_chunks_skipped_total` | Pieces of audio that slow listeners missed |
| `rsbs_events_dropped_total`, `rsbs_event_write_failures_total` | Lost records: the disk is full or too slow. **Should stay 0.** |
| `rsbs_events_suppressed_total` | Requests that were not recorded because one address sent more than 60 failed or 600 small ones a minute |
| `rsbs_mount_listeners`, `rsbs_mount_state`, `rsbs_mount_sent_bytes_total`, … | For each mount. State: 0 idle, 1 live, 2 hold, 3 backup mount, 4 backup file |
| `process_cpu_seconds_total`, `process_resident_memory_bytes` | Load of the engine |

Useful alarms: `rsbs_mount_state{station="radio1",mount="live"} != 1` for 2 minutes, any increase of the two
"lost records" counters, and the time until the certificate ends as seen from outside.

`http://127.0.0.1:8010/healthz` answers `ok` as long as the engine works.

## Disks and logs

- Each container keeps at most 30 MB of logs: `docker compose logs --tail 100 engine`
- If the panel or the database is down, records wait in the volume of the engine and are collected later.
- The 5651 archive grows with the number of connections and is not deleted before the end of its legal
  period. Watch the free space with your usual tools: when the disk is full, records are lost, although
  the streams continue.
