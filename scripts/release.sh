#!/bin/sh
# Builds all images for amd64 and arm64 and pushes them to a registry you are
# logged in to. Usage: scripts/release.sh ghcr.io/your-name/rootstation- 1.0.0
# Without arguments it builds arm64 images for this computer and checks that
# they start; this needs an emulator such as the one in Docker Desktop.
set -eu
cd "$(dirname "$0")/.."
export MSYS_NO_PATHCONV=1
targets="engine video panel media backup archive5651"
if [ $# = 0 ]; then
	for t in $targets; do
		docker buildx build -q --platform linux/arm64 --target "$t" --load -t "rsbs-arm64-$t" . >/dev/null
	done
	docker run --rm --platform linux/arm64 rsbs-arm64-engine version
	docker run --rm --platform linux/arm64 rsbs-arm64-video version
	docker run --rm --platform linux/arm64 rsbs-arm64-panel version
	docker run --rm --platform linux/arm64 rsbs-arm64-archive5651 version
	docker run --rm --platform linux/arm64 rsbs-arm64-backup version
	docker run --rm --platform linux/arm64 rsbs-arm64-media version
	docker run --rm --platform linux/arm64 --entrypoint ffmpeg rsbs-arm64-media -hide_banner -loglevel error -f lavfi -i sine=duration=2 -f null -
	echo "arm64 images: OK"
	exit 0
fi
[ $# = 2 ] || { echo "Usage: $0 [IMAGE_PREFIX VERSION]" >&2; exit 1; }
builder=rsbs-release
docker buildx inspect $builder >/dev/null 2>&1 || docker buildx create --name $builder --driver docker-container >/dev/null
for t in $targets; do
	docker buildx build --builder $builder --platform linux/amd64,linux/arm64 --target "$t" --build-arg VERSION="$2" \
		--sbom=true --provenance=mode=max --label org.opencontainers.image.licenses=LicenseRef-rootStation-Community-1.0 --label org.opencontainers.image.version="$2" \
		--label org.opencontainers.image.source=https://github.com/alptekinsunnetci/rootstation \
		-t "$1$t:$2" --push .
done
echo "Published. Servers use these images with IMAGE_PREFIX=$1 and VERSION=$2 in .env."
