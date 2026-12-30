#!/bin/bash
# Tests the installation, the update and the way back from a broken version, in
# Docker. The releases come from a server in the container.
cd "$(dirname "$0")/.." || exit 1
set -e
dir=$(mktemp -d)
trap 'rm -r "$dir"' EXIT
url=http://127.0.0.1:8000
tool() { docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -v "$PWD:/src:ro" -v "$dir:/w" -w /src golang:1.27-alpine go run ./cmd/release -key /w/key "$@"; }
docker build -q -f test/Dockerfile --build-arg BASE=ubuntu:24.04 -t seamless-clipboard-test:24.04 . >/dev/null &
tool new-key
for v in 0.0.1 0.0.2; do scripts/build.sh $v "$dir/key" "$dir/www/download/v$v" $url & done
wait
cp -r "$dir/www/download/v0.0.2" "$dir/www/download/v0.0.3"
printf '#!/bin/sh\necho broken >&2\nexit 1\n' >"$dir/www/download/v0.0.3/seamless-clipboard-linux-amd64"
tool 0.0.3 /w/www/download/v0.0.3
chmod -R a+rX "$dir"
docker run --rm -v "$dir/www:/www:ro" seamless-clipboard-test:24.04 /test/install-steps.sh
