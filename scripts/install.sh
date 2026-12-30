#!/bin/sh
# Installs Seamless Clipboard for this user. release.sh fills in the values.
set -eu
version='@VERSION@'
sha256='@SHA256@'
url="@URL@/download/v$version/seamless-clipboard-linux-amd64"

if [ "$(uname -s)-$(uname -m)" != Linux-x86_64 ]; then
    echo "There is no program for this system: $(uname -s) $(uname -m)" >&2
    exit 1
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
if command -v curl >/dev/null; then
    curl -fsSL -o "$tmp/seamless-clipboard" "$url"
else
    wget -qO "$tmp/seamless-clipboard" "$url"
fi
echo "$sha256  $tmp/seamless-clipboard" | sha256sum -c --quiet
chmod +x "$tmp/seamless-clipboard"
"$tmp/seamless-clipboard" install
