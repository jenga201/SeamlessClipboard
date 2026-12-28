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
asked() { grep -c 'asked for the text' /tmp/set; }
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

# A crash while our text is on the clipboard.
clipprobe set 'before the crash' >/dev/null 2>&1 &
crash=$!
sleep 2
kill -9 $crash $watch $set $large
sleep 1
echo "      paste after a crash gives: '$(other_paste 2>/dev/null)'"
other_copy 'after the crash'
sleep 1
check "local copy and paste works after a crash" "$(other_paste)" 'after the crash'

if [ $failed = 1 ]; then echo "--- watch"; cat /tmp/watch; echo "--- set"; cat /tmp/set; echo "--- large"; cat /tmp/large; echo "--- desktop"; tail -5 "$log"; fi
exit $failed
