#!/bin/bash
# Checks clipprobe on one headless desktop, in both directions.
# Runs in the test container: desktop.sh x11|sway|kwin|gnome
desktop=$1
. /test/session.sh
start_desktop
failed=0
check() { if [ "$2" = "$3" ]; then echo "ok    $1"; else echo "FAIL  $1: want '$3', got '$2'"; failed=1; fi; }

clipprobe watch >/tmp/watch 2>&1 &
watch=$!
sleep 1
sed -n 's/^backend/      backend/p' /tmp/watch
other_copy 'twelve bytes'
sleep 1
check "sees a copy from an application" "$(grep -c 'changed, 12 bytes' /tmp/watch)" 1
check "local copy and paste is not disturbed" "$(other_paste)" 'twelve bytes'

# The text comes one second late, as if another computer had to send it.
clipprobe -delay 1s set 'from clipprobe' >/tmp/set 2>&1 &
set=$!
sleep 3
asked() { grep -c 'asked for text/plain' /tmp/set; }
echo "      requests for the text before any paste: $(asked)"
before=$(asked)
check "an application pastes our text" "$(other_paste)" 'from clipprobe'
check "the text was fetched at paste time" "$(($(asked) > before))" 1
check "recognises its own content" "$(grep -c 'own content' /tmp/watch)" 1

other_copy 'a later copy, 24 bytes..'
sleep 1
check "sees a copy that replaces our text" "$(grep -c 'changed, 24 bytes' /tmp/set)" 1

# Large text, in both directions.
size=52428800
clipprobe -repeat $((size / 16)) set '0123456789abcdef' >/tmp/large 2>&1 &
large=$!
sleep 1
if [ "$desktop" != gnome ]; then
    check "an application pastes 50 MB" "$(other_paste | wc -c)" $size
fi
if [ -n "$DISPLAY" ]; then
    # xclip serves only one reader of large content at a time.
    kill $watch $set
    check "an X11 application pastes 50 MB" "$(timeout 20 xclip -selection clipboard -o | wc -c)" $size
    head -c $size /dev/zero | tr '\0' x | xclip -selection clipboard
    for _ in $(seq 40); do grep -q "changed, $size bytes" /tmp/large && break; sleep 0.25; done
    check "sees a copy of 50 MB" "$(grep -c "changed, $size bytes" /tmp/large)" 1
fi

# An image and formatted text, in both directions.
kill $watch $set $large 2>/dev/null
python3 /test/make_png.py 100 80 /tmp/small.png
python3 /test/make_png.py 3840 2160 /tmp/4k.png
printf '<meta charset="utf-8"><b>bold é</b>' >/tmp/bold.html
same() { cmp -s "$1" "$2" && echo same || echo different; }
sees() { # sees <type> <file>: an application copies the file
    rm -rf /tmp/saved; mkdir /tmp/saved
    clipprobe -save /tmp/saved watch >/tmp/watch-image 2>&1 &
    local probe=$!
    sleep 0.5
    copy_file "$1" "$2"
    for _ in $(seq 40); do grep -q "of $1" /tmp/watch-image && break; sleep 0.25; done
    kill $probe
    same "/tmp/saved/$(basename "$1")" "$2"
}
check "sees an image" "$(sees image/png /tmp/small.png)" same
check "sees a 4K image of 25 MB" "$(sees image/png /tmp/4k.png)" same
check "sees formatted text" "$(sees text/html /tmp/bold.html)" same
for image in small 4k; do
    clipprobe -html "$(cat /tmp/bold.html)" -image /tmp/$image.png set 'plain' >/tmp/image 2>&1 &
    probe=$!
    sleep 2
    rm -f /tmp/pasted; paste_file image/png
    check "an application pastes the $image image" "$(same /tmp/pasted /tmp/$image.png)" same
    rm -f /tmp/pasted; paste_file text/html
    check "and the formatted text" "$(same /tmp/pasted /tmp/bold.html)" same
    check "and the plain text" "$(other_paste)" plain
    kill $probe
done

# A crash while our text is on the clipboard.
clipprobe set 'before the crash' >/dev/null 2>&1 &
crash=$!
sleep 2
kill -9 $crash
sleep 1
echo "      paste after a crash gives: '$(other_paste 2>/dev/null)'"
other_copy 'after the crash'
sleep 1
check "local copy and paste works after a crash" "$(other_paste)" 'after the crash'

if [ $failed = 1 ]; then echo "--- watch"; cat /tmp/watch; echo "--- set"; cat /tmp/set; echo "--- large"; cat /tmp/large; echo "--- image"; cat /tmp/watch-image /tmp/image; echo "--- desktop"; tail -5 "$log"; fi
exit $failed
