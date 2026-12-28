#!/bin/bash
# Tests clipprobe on headless desktops in Docker. Needs only Docker.
cd "$(dirname "$0")/.." || exit 1
out=$(mktemp -d)
trap 'rm -r "$out"' EXIT
desktops="x11 sway kwin gnome"
releases="24.04 26.04"

release() {
    local image=seamless-clipboard-test:$1
    docker build -q -f test/Dockerfile --build-arg BASE=ubuntu:$1 -t "$image" . >/dev/null || return 1
    for d in $desktops; do
        (timeout 60 docker run --rm "$image" /test/desktop.sh $d >"$out/$1-$d" 2>&1 || touch "$out/failed") &
    done
    wait
}
for r in $releases; do (release $r || touch "$out/failed") & done
wait
for r in $releases; do
    for d in $desktops; do echo "== Ubuntu $r, $d"; cat "$out/$r-$d"; done
done
[ ! -e "$out/failed" ]
