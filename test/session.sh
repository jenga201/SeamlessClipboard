# Starts a headless desktop, and acts as an application on it. To source, with
# $desktop set to x11, sway, kwin or gnome.
log=/tmp/desktop.log
export XDG_CURRENT_DESKTOP=$desktop XDG_SESSION_TYPE=wayland

waitfor() { # waitfor <description> <command...>
    local what=$1; shift
    for _ in $(seq 100); do "$@" >/dev/null 2>&1 && return; sleep 0.2; done
    echo "ERROR: no $what"; tail -5 "$log"; exit 1
}
socket() { WAYLAND_DISPLAY=$(cd "$XDG_RUNTIME_DIR" && ls | grep -E '^wayland-[0-9]+$' | head -1); [ -n "$WAYLAND_DISPLAY" ]; }
xsocket() { DISPLAY=:$(ls /tmp/.X11-unix | grep -oE '^X[0-9]+$' | head -1 | tr -d X); [ "$DISPLAY" != : ]; }

start_desktop() {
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

[ "$desktop" = gnome ] && waitfor "GNOME Shell" js 1
return 0
}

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
copy_file() { # copy_file <type> <file>
    case $desktop in
    x11) xclip -selection clipboard -t "$1" "$2" >/dev/null 2>&1 ;; # it stays, and must not keep a pipe open
    gnome) js "$clipboard.set_content(imports.gi.St.ClipboardType.CLIPBOARD, '$1', new imports.gi.GLib.Bytes(imports.gi.GLib.file_get_contents('$2')[1]))" >/dev/null ;;
    *) wl-copy -t "$1" <"$2" ;;
    esac
}
paste_file() { # paste_file <type>: writes /tmp/pasted
    case $desktop in
    x11) timeout 10 xclip -selection clipboard -t "$1" -o >/tmp/pasted ;;
    gnome)
        js "$clipboard.get_content(imports.gi.St.ClipboardType.CLIPBOARD, '$1', (_, b) => { imports.gi.GLib.file_set_contents('/tmp/pasted', b.get_data()); })" >/dev/null
        sleep 2 ;;
    *) timeout 10 wl-paste -n -t "$1" >/tmp/pasted ;;
    esac
}
