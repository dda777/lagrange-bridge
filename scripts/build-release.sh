#!/bin/sh
# Builds lagrange-bridge for Linux and Windows and writes the SHA-256 sums beside
# the files.
#
#   scripts/build-release.sh [folder]    (the default is build/release)
#
# The same commit and the same version of Go give the same bytes: the date in the
# program is that of the commit, and no path of this computer gets into it. VERSION
# replaces the version, which otherwise is the tag of the commit.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
out=${1:-$root/build/release}
mkdir -p "$out"
out=$(cd "$out" && pwd)
cd "$root"

commit=$(git rev-parse --short=12 HEAD)
date=$(TZ=UTC0 git log -1 --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ)
version=${VERSION:-$(git describe --tags --always --abbrev=12 --match 'v*')}
version=${version#v}
if [ -n "$(git status --porcelain --untracked-files=no)" ]; then
	echo "warning: there are changes that are not committed" >&2
	commit=$commit-dirty
fi

package=github.com/dda777/lagrange-bridge/internal/version
flags="-s -w -buildid= -X $package.Version=$version -X $package.Commit=$commit -X $package.Date=$date"

build() {
	# Not empty: an empty GOFLAGS would let that of `go env -w` through.
	CGO_ENABLED=0 GOFLAGS=-trimpath GOOS=$1 GOARCH=amd64 GOAMD64=v1 \
		go build -buildvcs=false -ldflags "$flags" -o "$out/$2" ./cmd/lagrange-bridge
}
build linux lagrange-bridge-linux-amd64
build windows lagrange-bridge-windows-amd64.exe

cd "$out"
sha256sum lagrange-bridge-linux-amd64 lagrange-bridge-windows-amd64.exe >SHA256SUMS
echo "lagrange-bridge $version (commit $commit, $date) with $(go env GOVERSION):"
cat SHA256SUMS
