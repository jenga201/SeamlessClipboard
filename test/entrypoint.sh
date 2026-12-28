#!/bin/bash
# Prepares what a desktop expects from the system, then runs the test as a user.
install -d -m 1777 /tmp/.X11-unix
dbus-daemon --system --fork 2>/dev/null
# GNOME Shell does not start without a login manager.
python3 -m dbusmock --system --template logind >/dev/null 2>&1 &
sleep 1
exec setpriv --reuid=tester --regid=tester --init-groups \
    env HOME=/home/tester USER=tester dbus-run-session -- "$@" 2> >(grep -v '^dbus-' >&2)
