# syntax=docker/dockerfile:1
# All images of rootStation Broadcast Server. Select one with --target:
# engine, video, panel, media, backup, archive5651, loadtest

FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-fund --no-audit
COPY web/ ./
RUN npm run check && npm test && npm run build
# Texts of the licences of everything the images contain; they must be passed on.
RUN npm ls --omit=dev --all --parseable | tail -n +2 | sort -u | while read -r d; do \
      for f in "$d"/LICENSE* "$d"/license*; do [ ! -f "$f" ] || { printf '\n==== %s\n\n' "${d#/web/node_modules/}"; cat "$f"; }; done; \
    done >/licenses.txt; printf '\n==== Fluent UI System Icons\n\n' >>/licenses.txt; cat src/icons.LICENSE >>/licenses.txt

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
# The engine runs without root but must open ports 80 and 443 on the host network.
RUN apk add --no-cache libcap
COPY go.mod go.sum ./
RUN go mod download
COPY LICENSE ./
COPY cmd ./cmd
COPY internal ./internal
COPY web/embed.go ./web/
COPY --from=web /web/dist ./web/dist
COPY --from=web /licenses.txt /tmp/licenses.txt
RUN { printf 'rootStation Broadcast Server contains the following software of others.\n\n==== The Go programming language\n\n'; cat "$(go env GOROOT)/LICENSE"; \
      go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/... | sort -u | while read -r p v d; do \
        for f in "$d"/LICENSE* "$d"/NOTICE* "$d"/COPYRIGHT*; do [ ! -f "$f" ] || { printf '\n==== %s %s\n\n' "$p" "$v"; cat "$f"; }; done; \
      done; \
      printf '\n==== hls.js\n\n'; cat internal/engine/web/hls.js.LICENSE; printf '\n==== DejaVu fonts\n\n'; cat internal/panel/fonts/LICENSE; \
      cat /tmp/licenses.txt; } >/THIRD_PARTY_LICENSES
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X rootstation.com/broadcast-server/internal/engine.Version=$VERSION -X rootstation.com/broadcast-server/internal/video.Version=$VERSION -X main.version=$VERSION" \
      -o /out/ ./cmd/... && setcap cap_net_bind_service=+ep /out/engine
# New volumes take over owner and mode of these directories.
# These stay empty: at the first start Docker copies what is in them to the new volumes,
# for several containers at once, and may fail over that.
RUN for d in rootstation rootstation-panel rootstation-video rootstation-recordings rootstation-media rootstation-archive rootstation-backup; do mkdir -p -m 700 /rootfs/var/lib/$d; done && \
    mkdir -p -m 750 /rootfs/run/rootstation /rootfs/run/rootstation-media /rootfs/run/rootstation-video /rootfs/run/rootstation-transcode /rootfs/run/rootstation-forward && chmod 750 /rootfs/var/lib/rootstation-media && \
    mkdir -m 700 /rootfs/backups && \
    chown -R 10001:10001 /rootfs/backups /rootfs/var/lib /rootfs/run/rootstation* && mkdir -p -m 1777 /rootfs/tmp

FROM alpine:3.23 AS certs
RUN apk add --no-cache ca-certificates

FROM scratch AS base
COPY --from=certs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /rootfs /
COPY LICENSE /LICENSE
COPY --from=build /THIRD_PARTY_LICENSES /THIRD_PARTY_LICENSES
USER 10001:10001

FROM base AS loadtest
COPY --from=build /out/loadtest /loadtest
ENTRYPOINT ["/loadtest"]

FROM base AS panel
COPY --from=build /out/panel /panel
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=4s --start-period=60s CMD ["/panel", "health"]
ENTRYPOINT ["/panel"]

FROM base AS video
COPY --from=build /out/video /video
HEALTHCHECK --interval=15s --timeout=4s CMD ["/video", "health"]
ENTRYPOINT ["/video"]

FROM base AS archive5651
COPY --from=build /out/archive5651 /archive5651
EXPOSE 8095
HEALTHCHECK --interval=30s --timeout=4s CMD ["/archive5651", "-health"]
ENTRYPOINT ["/archive5651"]

FROM alpine:3.23 AS media
RUN apk upgrade --no-cache && apk add --no-cache ffmpeg
COPY --from=build /rootfs /
COPY --from=build /out/media /usr/local/bin/rootstation-media
COPY LICENSE /LICENSE
COPY --from=build /THIRD_PARTY_LICENSES /THIRD_PARTY_LICENSES
USER 10001:10001
EXPOSE 8090
HEALTHCHECK --interval=30s --timeout=4s CMD ["rootstation-media", "health"]
ENTRYPOINT ["rootstation-media"]

# Has pg_dump of the same version as the database.
FROM postgres:18-alpine AS backup
# gosu starts the database server; it is not used here.
RUN apk upgrade --no-cache && rm -f /usr/local/bin/gosu
COPY --from=build /rootfs /
COPY --from=build /out/backup /backup
COPY LICENSE /LICENSE
COPY --from=build /THIRD_PARTY_LICENSES /THIRD_PARTY_LICENSES
USER 10001:10001
ENTRYPOINT ["/backup"]
CMD []

FROM base AS engine
COPY --from=build /out/engine /engine
EXPOSE 80 443 1935 8000
HEALTHCHECK --interval=15s --timeout=4s CMD ["/engine", "-health", "http://127.0.0.1:8010/healthz"]
ENTRYPOINT ["/engine"]
