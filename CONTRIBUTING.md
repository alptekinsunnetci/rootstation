# Contributing

Thank you for helping. Small, focused changes are easiest to review. For something larger, open an issue first.

By contributing you agree to [section 8 of the licence](LICENSE): your change may be published under this licence and under
other terms. Do not copy code from Icecast or other streaming servers, and use only libraries under permissive licences
(MIT, BSD, ISC, Apache 2.0 and similar). Libraries under the GPL, LGPL or AGPL cannot be used.

## What is where

| Folder | |
|---|---|
| `cmd/` | The programs: `engine`, `panel`, `media`, `archive5651`, `backup`, and `loadtest` |
| `internal/audio` | Splits MP3 and AAC into frames |
| `internal/stream` | Ring buffer of a mount, HLS segments, what happens when a source fails |
| `internal/engine` | HTTP server of the engine: sources, listeners, HLS, player, TLS, edge servers |
| `internal/events` | Records waiting on disk until panel and archive have collected them |
| `internal/panel` | API, database, statistics, reports |
| `internal/archive` | 5651 archive |
| `internal/media` | Conversion with ffmpeg |
| `web/` | Panel interface: Vue and TypeScript |
| `web/e2e` | Browser tests |

Three rules hold the design together:

1. Every station and every record carries the id of its server.
2. Engine and panel talk only through the API. The stream must go on when the panel or a database is down.
3. The engine does not care whether its source is an encoder or another engine.

And two for data: no IP address goes into statistics, and no password, key or IP address into the logs of the containers.

## Tests

You need only Docker.

```sh
sh scripts/test.sh            # all Go tests with the race detector, in containers
sh scripts/test.sh quick      # without the ffmpeg tests
```

The interface:

```sh
cd web && npm ci && npm run check && npm test
```

`npm run dev` starts the interface for development; it needs a running panel on port 8080.

These need an installed server on the same computer, best a fresh one, with `FORWARD_PRIVATE=1` in `.env` for the test that
sends video on to another platform:

```sh
SETUP_CODE=… sh scripts/test-e2e.sh        # browser tests
SETUP_CODE=… sh scripts/test-cluster.sh    # edge servers fail while a browser listens
```

And these start everything they need:

```sh
sh scripts/test-acme.sh                               # certificate from a test authority, with renewal
sh scripts/test-encoders.sh                           # BUTT, Liquidsoap and libshout connect
sh scripts/loadtest.sh -listeners 2000 -duration 1m   # load test
```

After a change to the engine run the load test before and after it and state both results.

## Style

- Go: `gofmt` and `go vet`. Prefer the standard library to a new dependency.
- Identifiers and comments in English. Comments say why, not what.
- Texts of the interface are written in English in the code as `t('…')`; the Turkish text is in `web/src/tr.ts`. A test
  finds missing ones.
- Every fixed bug gets a test that fails without the fix.

## Release

`scripts/release.sh ghcr.io/your-name/rootstation- 1.0.0` builds the images for amd64 and arm64 and pushes them.
