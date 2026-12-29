# Browser tests. Chrome instead of Chromium, because only Chrome decodes AAC.
FROM mcr.microsoft.com/playwright:v1.66.1-noble
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg pulseaudio && rm -rf /var/lib/apt/lists/* \
 && echo 'autospawn = no' >>/etc/pulse/client.conf \
 && npx -y playwright@1.66.1 install chrome
WORKDIR /e2e
RUN npm init -y >/dev/null && npm install --no-fund --no-audit @playwright/test@1.66.1
ENV NODE_PATH=/e2e/node_modules
