# Development container: Go toolchain with race detector support, plus ffmpeg for end-to-end tests.
FROM golang:1.27.5-bookworm
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg jq openssl iproute2 && rm -rf /var/lib/apt/lists/*
WORKDIR /src
CMD ["sleep", "infinity"]
