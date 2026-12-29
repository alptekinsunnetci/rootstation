# Real encoders for scripts/test-encoders.sh
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
      butt ca-certificates curl ezstream ffmpeg openssl pulseaudio pulseaudio-utils xauth xvfb && rm -rf /var/lib/apt/lists/*
COPY encoders.sh /encoders.sh
