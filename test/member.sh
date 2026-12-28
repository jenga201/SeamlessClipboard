#!/bin/bash
# One computer of the group test, in its own container.
#   member.sh start x11|sway|kwin|gnome   start the desktop and wait
#   member.sh share                       start seamless-clipboard
#   member.sh copy <text> [times]         copy as an application
#   member.sh paste                       paste as an application
state=/tmp/member
case $1 in
start)
    desktop=$2
    . /test/session.sh
    start_desktop
    seamless-clipboard init >/tmp/init
    { declare -p desktop; export -p; } >$state
    sleep infinity ;;
share)
    . $state
    exec seamless-clipboard run >/tmp/share.log 2>&1 ;;
copy | paste)
    . $state
    . /test/session.sh
    if [ "$1" = paste ]; then other_paste; exit; fi
    # The text goes through a file: it can be too long for an argument.
    if [ -n "$3" ]; then
        head -c "$3" /dev/zero | tr '\0' "$2" | if [ -n "$WAYLAND_DISPLAY" ]; then wl-copy; else xclip -selection clipboard; fi
    else
        other_copy "$2"
    fi ;;
esac
