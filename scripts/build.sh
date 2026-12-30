#!/bin/bash
# Builds and signs the files of a release in Docker.
#   scripts/build.sh <version> <signing key> <folder> [url]
# The programs accept updates from this URL with this key. The key is only
# mounted in the container that signs, which has no network.
set -euo pipefail
cd "$(dirname "$0")/.."
version=$1 key=$(realpath "$2") out=$3
url=${4:-https://github.com/jenga201/SeamlessClipboard/releases}
mkdir -p "$out"
out=$(realpath "$out")
cache=${GO_CACHE:-seamless-clipboard-go}
image=golang:1.27-alpine
docker run --rm -v "$cache:/cache" $image chown "$(id -u):$(id -g)" /cache
run() { docker run --rm -u "$(id -u):$(id -g)" -e HOME=/cache -e GOPATH=/cache/go -e CGO_ENABLED=0 -v "$PWD:/src:ro" -v "$out:/out" -w /src "$@"; }

run -v "$cache:/cache" $image go build -trimpath -buildvcs=false -o /out/release-tool ./cmd/release
sign() { run --network none -v "$key:/key:ro" $image /out/release-tool -key /key "$@"; }
public=$(sign public-key)
if [ $# -lt 4 ] && ! grep -qF "\"$public\"" cmd/seamless-clipboard/start.go; then
    echo "this is not the signing key of the installed programs"; exit 1
fi
flags="-s -w -X main.version=$version -X main.updateURL=$url -X main.updateKey=$public"
run -v "$cache:/cache" -e flags="$flags" $image sh -euc '
    GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags "$flags" -o /out/seamless-clipboard-linux-amd64 ./cmd/seamless-clipboard
    GOOS=windows GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags "$flags -H windowsgui" -o /out/seamless-clipboard-windows-amd64.exe ./cmd/seamless-clipboard'
sign "$version" /out
rm "$out/release-tool"
fill() {
    local sum
    sum=$(sha256sum "$out/$2" | cut -d' ' -f1)
    sed "s|@VERSION@|$version|; s|@SHA256@|$sum|; s|@URL@|$url|" "scripts/$1" >"$out/$1"
}
fill install.sh seamless-clipboard-linux-amd64
fill install.ps1 seamless-clipboard-windows-amd64.exe
