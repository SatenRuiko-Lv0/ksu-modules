#!/system/bin/sh
MODDIR="${0%/*}"

(
    tries=0
    while [ "$(getprop sys.boot_completed 2>/dev/null)" != "1" ] && [ "$tries" -lt 120 ]; do
        sleep 1
        tries=$((tries + 1))
    done
    sleep 3
    exec "$MODDIR/bin/batt_sim" "$MODDIR" >/dev/null 2>&1
) >/dev/null 2>&1 < /dev/null &
