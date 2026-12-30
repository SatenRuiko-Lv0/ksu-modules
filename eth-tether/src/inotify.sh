#!/system/bin/sh
# Live KSU/Magisk module enable/disable handler (inotifyd)

MODDIR="${0%/*}"
events="$1"
monitor_dir="$2"
monitor_file="$3"

[ "$monitor_file" = "disable" ] || exit 0
case "$events" in
    *d*|*n*) ;;
    *) exit 0 ;;
esac

unset ASH_STANDALONE
if [ -f "${MODDIR}/disable" ]; then
    /system/bin/sh "${MODDIR}/eth_tether.sh" stop >/dev/null 2>&1 < /dev/null &
else
    /system/bin/sh "${MODDIR}/eth_tether.sh" ensure >/dev/null 2>&1 < /dev/null &
fi
