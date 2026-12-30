#!/bin/bash
# Tests, builds, signs and publishes a release from the current commit of main.
#   KEY=<signing key> scripts/release.sh <version>
# Needs Docker, and the GitHub command line tool with a login (GH=<path>).
set -euo pipefail
cd "$(dirname "$0")/.."
version=$1 gh=${GH:-gh} tag=v$1
[ -z "$(git status --porcelain)" ] || { echo "there are changes that are not committed"; exit 1; }
[ "$(git branch --show-current)" = main ] || { echo "this is not main"; exit 1; }
git fetch -q --tags origin main
git merge-base --is-ancestor origin/main HEAD || { echo "main on GitHub has other commits"; exit 1; }
[ -z "$(git tag -l "$tag")" ] || { echo "$tag exists already"; exit 1; }
"$gh" auth status >/dev/null

logs=$(mktemp -d)
echo "testing, the logs are in $logs"
docker run --rm -v seamless-clipboard-race:/root -v "$PWD:/src:ro" -w /src golang:1.27 go test -race ./... >"$logs/unit" 2>&1 & unit=$!
test/run.sh >"$logs/desktops" 2>&1 & desktops=$!
wait $unit || { echo "FAIL $logs/unit"; exit 1; }
wait $desktops || { echo "FAIL $logs/desktops"; exit 1; }
for t in group install; do
    "test/$t.sh" >"$logs/$t" 2>&1 || { echo "FAIL $logs/$t"; exit 1; }
done

out=$PWD/bin/$tag
scripts/build.sh "$version" "$KEY" "$out"
git tag -a "$tag" -m "Version $version"
git push origin main "$tag"
cd "$out"
# A draft first: nobody must see a release without all its files.
"$gh" release create "$tag" -R jenga201/SeamlessClipboard --verify-tag --draft --title "$version" --generate-notes ./*
"$gh" release edit "$tag" -R jenga201/SeamlessClipboard --draft=false --latest
