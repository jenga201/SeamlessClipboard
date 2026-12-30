#!/bin/bash
# The part of install.sh that runs in the container.
desktop=x11
. /test/session.sh
start_desktop
cp -r /www /tmp/www
latest() { mkdir -p /tmp/www/latest; ln -sfn "/tmp/www/download/v$1" /tmp/www/latest/download; }
latest 0.0.1
(cd /tmp/www && exec python3 -m http.server --bind 127.0.0.1 8000 >/tmp/http.log 2>&1) &
sleep 1

program=~/.local/bin/seamless-clipboard
log=~/.local/state/seamless-clipboard/log.txt
config=~/.config/seamless-clipboard/config.json
failed=0
result() { if [ "$1" = 0 ]; then echo "ok    $2"; else echo "FAIL  $2"; failed=1; fi; }
logged() { grep -q -- "$1" "$log"; }
within() { # within <seconds> <command...>
    local end=$((SECONDS + $1)); shift
    until "$@"; do [ $SECONDS -lt $end ] || return 1; sleep 0.2; done
}
running() { pgrep -fc "seamless-clipboard .*$1"; }
login() { # starts the program as the desktop does at login
    eval "$(sed -n 's/^Exec=//p' ~/.config/autostart/seamless-clipboard.desktop) &"
}

curl -fsSL http://127.0.0.1:8000/latest/download/install.sh | sh >/tmp/install.log 2>&1
result $? "the install command"
[ "$($program version)" = 0.0.1 ]; result $? "the program is there"
within 5 logged 'no peers'; result $? "it waits for a complete config"
sed -i 's/"peers": \[\]/"peers": [{"name": "other", "address": "127.0.0.1:9", "fingerprint": "'"$(printf 'ab%.0s' $(seq 32))"'"}]/' $config
within 5 logged 'clipboard ready.*version=0.0.1'; result $? "it starts when the config is complete"
other_copy 'before the update'

pkill -9 -f -- '-supervised run'
within 5 sh -c "[ \$(grep -c 'clipboard ready' $log) = 2 ]"; result $? "it starts again after a crash"

login; sleep 2
[ "$(running start)" = 1 ] && [ "$(running supervised)" = 1 ]; result $? "a second login replaces the first"

latest 0.0.2
within 20 logged 'clipboard ready.*version=0.0.2'; result $? "it updates itself"
[ "$(other_paste)" = 'before the update' ]; result $? "the clipboard is not touched"
[ "$($program version)" = 0.0.2 ]; result $? "the program file is the new version"

latest 0.0.3
login
within 20 logged 'going back'; result $? "a broken version is replaced by the one before"
within 5 sh -c "tail -5 $log | grep -q 'clipboard ready.*version=0.0.2'"; result $? "the version before runs again"
login; sleep 13
[ "$(grep -c 'to=0.0.3' $log)" = 1 ]; result $? "the broken version is not tried again"

sed -i 's/{/{"auto_update": false,/' $config
rm ~/.config/seamless-clipboard/bad-version
login; sleep 13
[ "$(grep -c 'to=0.0.3' $log)" = 1 ]; result $? "auto_update off"

$program uninstall >/tmp/uninstall.log 2>&1; result $? "uninstall"
[ "$(running .)" = 0 ] && [ ! -e $program ] && [ ! -e ~/.config/autostart/seamless-clipboard.desktop ] && [ -e $config ]
result $? "nothing is left but the key and the config"
if [ $failed = 1 ]; then cat /tmp/install.log /tmp/uninstall.log "$log"; ps aux | grep seamless; ls -la ~/.local/bin; fi
exit $failed
