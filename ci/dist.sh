#!/bin/sh
# Makes the files of the release $VERSION in dist/: borgy for each system, and SHA256SUMS.
# Without VERSION, it is a borgy that comes from no release.
set -eu

if [ -n "${VERSION-}" ]; then
	printf '%s' "$VERSION" | grep -Eqx 'v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?' || {
		echo "VERSION=$VERSION: want a tag, such as v1.2.3" >&2
		exit 1
	}
fi
rm -rf dist
mkdir dist
for platform in linux-amd64 linux-arm64; do
	GOOS=${platform%-*} GOARCH=${platform#*-} go build -trimpath -ldflags "-s -w -X github.com/lachaloupe/cli.Version=${VERSION-}" -o "dist/borgy-$platform" ./cmd/borgy
done
cd dist
sha256sum borgy-* >SHA256SUMS
