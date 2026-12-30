#!/bin/bash
# Tests seamless-clipboard with computers in Docker: X11, KDE and GNOME, and one
# with X11 and version 0.1.1, which only knows text.
# The GNOME computer does not listen, like a laptop with a closed firewall.
cd "$(dirname "$0")/.." || exit 1
port=7719
names=(x11 kwin gnome old)
releases=(24.04 24.04 26.04 24.04)
old=https://github.com/jenga201/SeamlessClipboard/releases/download/v0.1.1/seamless-clipboard-linux-amd64
declare -A id ip fp

for r in 24.04 26.04; do
    docker build -q -f test/Dockerfile --build-arg BASE=ubuntu:$r -t seamless-clipboard-test:$r . >/dev/null &
done
wait
trap 'docker stop -t 1 ${id[@]} >/dev/null' EXIT
for i in "${!names[@]}"; do
    n=${names[i]}
    id[$n]=$(docker run -d --rm "seamless-clipboard-test:${releases[i]}" /test/member.sh start "${n/old/x11}") || exit 1
    ip[$n]=$(docker inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}' "${id[$n]}")
done
on() { local n=$1; shift; timeout 30 docker exec -u tester -e HOME=/home/tester -e XDG_RUNTIME_DIR=/run/tester "${id[$n]}" "$@"; }
member() { local n=$1; shift; on "$n" /test/member.sh "$@"; }
until_ok() { for _ in $(seq 60); do "$@" >/dev/null 2>&1 && return; sleep 0.25; done; return 1; }

for n in "${names[@]}"; do
    until_ok on "$n" test -s /tmp/member || { echo "ERROR: $n did not start"; docker logs "${id[$n]}" | tail; exit 1; }
    fp[$n]=$(on "$n" sed -n 's/^fingerprint *//p' /tmp/init)
done
for n in "${names[@]}"; do
    listen="${ip[$n]}:$port"
    [ "$n" = gnome ] && listen=
    peers=
    for p in "${names[@]}"; do
        [ "$p" = "$n" ] && continue
        address="${ip[$p]}:$port"
        [ "$p" = gnome ] && address=
        peers="$peers,{\"name\":\"$p\",\"address\":\"$address\",\"fingerprint\":\"${fp[$p]}\"}"
    done
    on "$n" sh -c "echo '{\"listen\":\"$listen\",\"peers\":[${peers#,}]}' >~/.config/seamless-clipboard/config.json"
    if [ "$n" = old ]; then
        on old sh -c "curl -fsSLo /tmp/old $old && chmod +x /tmp/old" || exit 1
        member old share /tmp/old &
    else
        member "$n" share &
    fi
done

failed=0
result() { if [ "$1" = 0 ]; then echo "ok    $2"; else echo "FAIL  $2"; failed=1; fi; }
pastes() { [ "$(member "$1" paste 2>/dev/null)" = "$2" ]; }
logged() { on "$1" grep -c "$2" /tmp/share.log; }
connected() { [ "$(logged "$1" 'msg=connected')" -ge 3 ]; }
for n in "${names[@]}"; do until_ok connected "$n" || result 1 "$n connects"; done

for from in "${names[@]}"; do
    text="copied on $from"
    member "$from" copy "$text"
    for to in "${names[@]}"; do
        until_ok pastes "$to" "$text"; result $? "$from to $to"
    done
done

# A 4K image of 25 MB, in both directions.
hash_is() { [ "$(member "$1" paste-file "$2")" = "$3" ]; }
for from in x11 gnome; do
    on $from python3 /test/make_png.py 3840 2160 /tmp/4k.png
    want=$(on $from sh -c 'sha256sum </tmp/4k.png')
    member $from copy-file image/png /tmp/4k.png
    for to in x11 kwin gnome; do
        [ $to = $from ] && continue
        sleep 1
        begin=$(date +%s%N)
        until_ok hash_is $to image/png "$want"; result $? "a 4K image from $from to $to ($((($(date +%s%N) - begin) / 1000000)) ms with the test)"
    done
done
[ "$(member old paste)" = "copied on old" ]; result $? "version 0.1.1 ignores an image"

# Formatted text keeps its format.
on kwin sh -c 'printf "<meta charset=\"utf-8\"><b>bold</b>" >/tmp/bold.html'
want=$(on kwin sh -c 'sha256sum </tmp/bold.html')
member kwin copy-file text/html /tmp/bold.html
for to in x11 gnome; do until_ok hash_is $to text/html "$want"; result $? "formatted text from kwin to $to"; done
member old copy "text from the old version"
for to in x11 kwin gnome; do until_ok pastes $to "text from the old version"; result $? "old to $to after formats that it does not know"; done

# 20 MB: more than any desktop reads by itself.
size=20000000
member x11 copy z $size
sleep 2
fetches() { for n in kwin gnome; do logged $n 'msg=fetching.*bytes=20000000'; done | paste -sd ' '; }
[ "$(on kwin grep -c 'msg=fetching.*bytes=20000000' /tmp/share.log)" = 0 ]; result $? "20 MB does not move before a paste on KDE"
echo "      early fetches of 20 MB (KDE, GNOME): $(fetches)"
[ "$(member kwin paste | wc -c)" = $size ]; result $? "20 MB pastes on KDE"

# Sleep: the computer stops for longer than the idle timeout.
docker pause "${id[gnome]}" >/dev/null
member x11 copy "while gnome slept"
sleep 18
docker unpause "${id[gnome]}" >/dev/null
begin=$SECONDS
until_ok pastes gnome "while gnome slept"; result $? "gnome has the latest copy after sleep ($((SECONDS - begin)) s)"
member gnome copy "gnome is back"
until_ok pastes x11 "gnome is back"; result $? "a copy on gnome after sleep"

# The computer with the content goes away before a paste.
member x11 copy q $size
sleep 1
docker pause "${id[x11]}" >/dev/null
begin=$SECONDS
[ -z "$(member kwin paste 2>/dev/null)" ]; result $? "a paste from a sleeping computer is empty ($((SECONDS - begin)) s)"
member kwin copy "kwin goes on"
until_ok pastes kwin "kwin goes on"; result $? "local copy and paste while another computer sleeps"
until_ok pastes gnome "kwin goes on"; result $? "the others go on too"
docker unpause "${id[x11]}" >/dev/null
until_ok pastes x11 "kwin goes on"; result $? "the sleeping computer catches up"

echo "      offers per computer, for echo loops: $(for n in "${names[@]}"; do echo -n "$n $(logged "$n" 'copied') "; done)"
if [ $failed = 1 ] || [ "$1" = -v ]; then for n in "${names[@]}"; do echo "--- $n"; on "$n" cat /tmp/share.log; done; fi
exit $failed
