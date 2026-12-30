#!/system/bin/sh
# Late boot hook: enforce net & thermal state after vendor post_boot, then exit (0 KB RAM)
MODDIR="${0%/*}"
(
    tries=0
    while [ "$(getprop sys.boot_completed 2>/dev/null)" != "1" ] && [ "$tries" -lt 90 ]; do
        sleep 1
        tries=$((tries + 1))
    done
    sleep 3
    sh "${MODDIR}/apply.sh" boot >/dev/null 2>&1
) >/dev/null 2>&1 < /dev/null &
