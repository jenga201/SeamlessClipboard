#!/bin/bash
# Starts one headless desktop and checks clipprobe on it, in both directions.
# Runs in the test container: desktop.sh x11|sway|kwin|gnome
desktop=$1
log=/tmp/desktop.log
export XDG_CURRENT_DESKTOP=$desktop XDG_SESSION_TYPE=wayland

waitfor() { # waitfor <description> <command...>
    local what=$1; shift
    for _ in $(seq 100); do "$@" >/dev/null 2>&1 && return; sleep 0.2; done
    echo "ERROR: no $what"; tail -5 "$log"; exit 1
}
socket() { WAYLAND_DISPLAY=$(cd "$XDG_RUNTIME_DIR" && ls | grep -E '^wayland-[0-9]+$' | head -1); [ -n "$WAYLAND_DISPLAY" ]; }
xsocket() { DISPLAY=:$(ls /tmp/.X11-unix | grep -oE '^X[0-9]+$' | head -1 | tr -d X); [ "$DISPLAY" != : ]; }

case $desktop in
x11)
    export XDG_SESSION_TYPE=x11
    Xvfb :7 >"$log" 2>&1 & ;;
sway)
    WLR_BACKENDS=headless WLR_RENDERER=pixman WLR_LIBINPUT_NO_DEVICES=1 \
        sway -c /dev/null >"$log" 2>&1 & ;;
kwin)
    KWIN_COMPOSE=Q kwin_wayland --virtual --xwayland --no-lockscreen >"$log" 2>&1 & ;;
gnome)
    # Unsafe mode lets the test act as an application through the shell.
    gnome-shell --headless --unsafe-mode --virtual-monitor 1280x800 >"$log" 2>&1 & ;;
esac
if [ "$desktop" = x11 ]; then
    export DISPLAY=:7
    waitfor "X server" test -e /tmp/.X11-unix/X7
else
    waitfor "Wayland socket" socket
    export WAYLAND_DISPLAY
fi
if [ "$desktop" = gnome ]; then
    waitfor "X socket" xsocket
    export DISPLAY
    # Xwayland starts on the first connection and only accepts its cookie.
    XAUTHORITY=$(ls "$XDG_RUNTIME_DIR"/.mutter-Xwaylandauth.* | head -1); export XAUTHORITY
fi

# js runs code in GNOME Shell.
js() { gdbus call --session --dest org.gnome.Shell --object-path /org/gnome/Shell --method org.gnome.Shell.Eval "$1"; }
clipboard='imports.gi.St.Clipboard.get_default()'
other_copy() {
    case $desktop in
    x11) printf %s "$1" | xclip -selection clipboard ;;
    gnome) js "$clipboard.set_text(imports.gi.St.ClipboardType.CLIPBOARD, '$1')" >/dev/null ;;
    *) printf %s "$1" | wl-copy ;;
    esac
}
other_paste() {
    case $desktop in
    x11) timeout 5 xclip -selection clipboard -o ;;
    gnome)
        js "global.pasted = ''; $clipboard.get_text(imports.gi.St.ClipboardType.CLIPBOARD, (_, t) => { global.pasted = t; })" >/dev/null
        sleep 2; js global.pasted | sed -E "s/^\(true, '\"(.*)\"'\)$/\1/" ;;
    *) timeout 5 wl-paste -n ;;
    esac
}
[ "$desktop" = gnome ] && waitfor "GNOME Shell" js 1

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
